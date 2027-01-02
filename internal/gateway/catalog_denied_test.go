package gateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCatalogDenialBackoffAndRecovery(t *testing.T) {
	var calls atomic.Int32
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != catalogPath {
			t.Errorf("unexpected request %s", r.URL.Path)
			return
		}
		if calls.Add(1) == 2 {
			w.WriteHeader(403)
			fmt.Fprint(w, `{"code":200114,"message":"无权访问模型服务"}`)
			return
		}
		models(w)
	})
	a := g.accounts["one"]
	ctx := context.Background()
	if _, p := g.catalog(ctx, a, false); p != nil {
		t.Fatal(p)
	}
	if _, p := g.catalog(ctx, a, true); p == nil || p.Code != "catalog_denied" || p.Wait <= 0 {
		t.Fatal("expected catalog-only denial", p)
	}
	if until := number(public(a, g.config())["catalog_denied_until"]); int64(until) <= time.Now().Unix() {
		t.Fatal("missing catalog cooldown in admin state")
	}
	if a.Hold != "" || a.Failures != 0 || a.Until != 0 || a.Reason != "" {
		t.Fatal("catalog denied caused an account penalty", a.Hold, a.Reason)
	}
	if _, _, p := g.acquire(ctx, &call{model: "other"}, nil); p == nil || p.Code != "catalog_denied" {
		t.Fatal("routed from stale catalog", p)
	}
	if _, p := g.catalog(ctx, a, true); p == nil || !p.Local || calls.Load() != 2 {
		t.Fatal("repeated denied request", p, calls.Load())
	}
	if body := check(t, request(g, "/admin/risks", nil), 200); !strings.Contains(body, `"code":"200114"`) || !strings.Contains(body, `"kind":"catalog"`) {
		t.Fatal("missing catalog audit", body)
	}
	a.catalogFinished = time.Now().Add(-24 * time.Hour)
	if cat, p := g.catalog(ctx, a, false); p != nil || cat["other-p"] == nil || calls.Load() != 3 {
		t.Fatal("did not refresh after cooldown", p, calls.Load())
	}
}

func TestCatalogDenialSkipsOnlyAffectedAccount(t *testing.T) {
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) == "up-token" {
			fmt.Fprint(w, `{"code":200114}`)
			return
		}
		models(w)
	})
	if _, err := g.importOne(obj{"uid": "two", "access_token": "healthy"}); err != nil {
		t.Fatal(err)
	}
	view := obj{}
	if data, p := g.adminModels(context.Background(), view, true); p != nil || len(data) == 0 || object(view["one"])["error"] != "catalog_denied" {
		t.Fatal("partial catalog", view, p)
	}
	x := &call{model: "other"}
	owner, model, p := g.acquire(context.Background(), x, nil)
	if p != nil || owner.UID != "two" || model != "other-p" {
		t.Fatal("healthy catalog not used", p)
	}
	g.release(owner, x, nil)
}

func TestCatalogDenialPreservesReview(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"strict", `{"code":200114}`},
		{"refresh", `{"code":200114}`},
		{"suspended", `{"code":200114,"message":"account has been suspended"}`},
		{"outer suspension", `{"code":200114,"message":"账号已被封禁","error":{"message":"denied"}}`},
		{"policy type", `{"code":200114,"error":{"type":"policy_block"}}`},
		{"policy", `{"code":200114,"error":{"code":"policy_block"}}`},
		{"restricted", `{"code":200108}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := setup(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.name == "refresh" && !strings.HasSuffix(r.URL.Path, "/refresh") {
					t.Error(r.URL.Path)
				}
				w.WriteHeader(403)
				fmt.Fprint(w, tc.body)
			})
			a := g.accounts["one"]
			if tc.name == "strict" {
				g.cfg.Config.ModelDeniedCooldown = 0
			}
			if tc.name == "refresh" {
				a.Exp = time.Now().Unix() - 1
			}
			if _, p := g.catalog(context.Background(), a, true); p == nil || !restricted(p.Code) || a.Hold != "review" {
				t.Fatal("lost account protection", p, a.Hold)
			}
		})
	}
}

func TestCatalogDenialConcurrentRefreshAndReauthorization(t *testing.T) {
	var calls atomic.Int32
	g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if bearer(r) == "up-token" {
			fmt.Fprint(w, `{"code":200114}`)
			return
		}
		models(w)
	})
	a := g.accounts["one"]
	results := make(chan *problem, 8)
	for range cap(results) {
		go func() { _, p := g.catalog(context.Background(), a, true); results <- p }()
	}
	for range cap(results) {
		if p := <-results; p == nil || p.Code != "catalog_denied" {
			t.Fatal(p)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("got %d catalog requests during backoff", calls.Load())
	}
	if _, err := g.importOne(obj{"uid": "one", "access_token": "new-token"}); err != nil {
		t.Fatal(err)
	}
	if cat, p := g.catalog(context.Background(), a, false); p != nil || cat["other-p"] == nil || calls.Load() != 2 {
		t.Fatal("old denial survived reauthorization", p, calls.Load())
	}
}
