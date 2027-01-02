package gateway

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRecoveryLoginAndExpiredCooldown(t *testing.T) {
	for _, hold := range []string{"login", ""} {
		t.Run("hold_"+hold, func(t *testing.T) {
			var refreshes, probes atomic.Int32
			var service *gateway
			service = setup(t, func(writer http.ResponseWriter, req *http.Request) {
				switch {
				case strings.HasSuffix(req.URL.Path, "/refresh") && hold == "login":
					refreshes.Add(1)
					fmt.Fprint(writer, `{"data":{"access_token":"new-access","refresh_token":"next-refresh"}}`)
				case strings.HasSuffix(req.URL.Path, "/balance"):
					probes.Add(1)
					if hold == "login" {
						if req.Header.Get("Authorization") != "Bearer new-access" {
							t.Error("probe did not use rotated credential")
						}
						service.mu.Lock()
						if service.accounts["one"].Hold != "login" {
							t.Error("login hold cleared before probe succeeded")
						}
						service.mu.Unlock()
					}
					fmt.Fprint(writer, `{"available_points":12}`)
				default:
					t.Errorf("unexpected request %s", req.URL.Path)
				}
			})
			acct := service.accounts["one"]
			past := time.Now().Unix() - 300
			acct.Hold, acct.Reason, acct.HeldAt, acct.Failures, acct.Until, acct.RateUntil = hold, "transport", past, 3, past, past
			service.maintain(context.Background(), maintenance{acct, "recovery"})
			service.maintain(context.Background(), maintenance{acct, "recovery"})
			if probes.Load() != 1 || acct.Hold != "" || acct.Reason != "" || acct.Failures != 0 || acct.HeldAt != 0 || acct.Until != 0 || acct.pending != "" {
				t.Fatalf("probes=%d hold=%q reason=%q failures=%d", probes.Load(), acct.Hold, acct.Reason, acct.Failures)
			}
			code := "auto_probe"
			if hold == "login" {
				code = "auto_refresh"
				if refreshes.Load() != 1 || acct.Refresh != "next-refresh" {
					t.Fatal("expected one persisted rotation")
				}
			}
			if !strings.Contains(check(t, request(service, "/admin/risks", nil), 200), `"code":"`+code+`"`) {
				t.Fatal("missing recovery audit")
			}
			restarted, err := newGateway(service.dir)
			if err != nil || restarted.accounts["one"].Hold != "" || restarted.accounts["one"].Failures != 0 || restarted.accounts["one"].Refresh != acct.Refresh {
				t.Fatal("recovery did not survive restart", err)
			}
		})
	}
}

func TestRecoverySafetyGates(t *testing.T) {
	future := time.Now().Unix() + 600
	for name, block := range map[string]func(*account, *Config){
		"review":          func(acct *account, cfg *Config) { acct.Hold, acct.Reason = "review", "200108" },
		"pending":         func(acct *account, cfg *Config) { acct.pending = digest(acct.Refresh) },
		"uncertain":       func(acct *account, cfg *Config) { acct.Reason = "refresh_uncertain" },
		"missing refresh": func(acct *account, cfg *Config) { acct.Refresh = "" },
		"disabled":        func(acct *account, cfg *Config) { acct.Disabled = true },
		"paused tasks":    func(acct *account, cfg *Config) { acct.TasksOff = true },
		"active":          func(acct *account, cfg *Config) { acct.active = 1 },
		"busy":            func(acct *account, cfg *Config) { acct.busy = 1 },
		"cooldown":        func(acct *account, cfg *Config) { acct.Until = future },
		"rate":            func(acct *account, cfg *Config) { acct.RateUntil = future },
		"stop":            func(acct *account, cfg *Config) { cfg.Stop = true },
		"paused":          func(acct *account, cfg *Config) { cfg.Enabled = false },
	} {
		t.Run(name, func(t *testing.T) {
			service := localAccounts(t)
			acct := service.accounts["one"]
			acct.Hold, acct.Reason, acct.storageError = "login", "auth", true
			block(acct, &service.cfg.Config)
			service.maintain(context.Background(), maintenance{acct, "recovery"})
			request(service, "/admin/accounts/probe-recover", obj{"uid": "one"})
			if !acct.storageError || acct.Hold == "" {
				t.Fatal("protected account was modified")
			}
			acct.storageError = false
			service.maintain(context.Background(), maintenance{acct, "recovery"})
			request(service, "/admin/accounts/probe-recover", obj{"uid": "one"})
		})
	}
	for _, reason := range []string{"200001", "200003", "200009", "invalid_refresh", "session_capped"} {
		t.Run(reason, func(t *testing.T) {
			service := localAccounts(t)
			acct := service.accounts["one"]
			acct.Hold, acct.Reason = "login", reason
			service.maintain(context.Background(), maintenance{acct, "recovery"})
			request(service, "/admin/accounts/probe-recover", obj{"uid": "one"})
			if acct.Hold != "login" || acct.Reason != reason {
				t.Fatal("permanent rejection was cleared")
			}
		})
	}
}

func TestRecoveryBoundedRefresh(t *testing.T) {
	var calls atomic.Int32
	service := setup(t, func(writer http.ResponseWriter, req *http.Request) {
		if !strings.HasSuffix(req.URL.Path, "/refresh") {
			t.Errorf("unexpected probe: %s", req.URL.Path)
		}
		calls.Add(1)
		writer.WriteHeader(401)
		fmt.Fprint(writer, `{"message":"temporarily unavailable"}`)
	})
	service.cfg.Config.Auth, service.cfg.Config.AuthMax = 40, 70
	acct := service.accounts["one"]
	acct.Hold, acct.Reason = "login", "auth"
	for index, delay := range []int64{40, 70, 0} {
		acct.nextRecoveryAt = 0
		start := time.Now().Unix()
		service.maintain(context.Background(), maintenance{acct, "recovery"})
		if acct.recoveryAttempts != index+1 || acct.Hold != "login" || acct.pending != "" {
			t.Fatalf("attempt %d: failures=%d hold=%s pending=%t", index+1, acct.recoveryAttempts, acct.Hold, acct.pending != "")
		}
		if delay > 0 && (acct.nextRecoveryAt < start+delay || acct.nextRecoveryAt > time.Now().Unix()+delay) {
			t.Fatalf("unexpected backoff: %d, want %d", acct.nextRecoveryAt-start, delay)
		}
		service.maintain(context.Background(), maintenance{acct, "recovery"})
		if calls.Load() != int32(index+1) {
			t.Fatal("automatic refresh ignored backoff or attempt cap")
		}
	}
	if issue := service.probeRecoverAccount(context.Background(), acct); issue == nil || calls.Load() != 3 {
		t.Fatal("manual request bypassed hard cap")
	}
}

func TestRecoveryRefusalOrUncertainRefresh(t *testing.T) {
	for _, mode := range []string{"permanent", "uncertain", "review", "probe_failed", "quota"} {
		t.Run(mode, func(t *testing.T) {
			var rotations, probes atomic.Int32
			service := setup(t, func(writer http.ResponseWriter, req *http.Request) {
				if strings.HasSuffix(req.URL.Path, "/balance") {
					probes.Add(1)
					writer.WriteHeader(401)
					fmt.Fprint(writer, `{"code":"invalid_refresh"}`)
					return
				}
				if !strings.HasSuffix(req.URL.Path, "/refresh") {
					t.Errorf("unexpected call to %s", req.URL.Path)
				}
				rotations.Add(1)
				switch mode {
				case "permanent":
					fmt.Fprint(writer, `{"code":"error","data":{"error_code":"200003"}}`)
				case "uncertain":
					http.Error(writer, "network failure", 503)
				case "review":
					fmt.Fprint(writer, `{"code":200109}`)
				default:
					fmt.Fprint(writer, `{"access_token":"rotated-access","refresh_token":"rotated-refresh"}`)
				}
			})
			acct := service.accounts["one"]
			acct.Hold, acct.Reason = "login", "auth"
			if mode == "quota" {
				service.cfg.Config.Daily, service.cfg.Config.RecoveryMaxAuthAttempts = 1, 1
			}
			if issue := service.probeRecoverAccount(context.Background(), acct); issue == nil {
				t.Fatal("failed recovery reported success")
			}
			if mode == "uncertain" && acct.pending == "" || mode == "permanent" && acct.Reason != "200003" || mode == "review" && acct.Hold != "review" || mode == "probe_failed" && acct.Reason != "invalid_refresh" {
				t.Fatalf("lost rejection: hold=%q reason=%q marker=%t", acct.Hold, acct.Reason, acct.pending != "")
			}
			if mode == "quota" && (acct.recoveryAttempts != 1 || acct.Refresh != "rotated-refresh") {
				t.Fatal("rotation must be counted even if the subsequent probe is refused locally")
			}
			acct.nextRecoveryAt = 0
			acct.refreshed = time.Time{}
			service.cfg.Config.Daily = 0
			service.maintain(context.Background(), maintenance{acct, "recovery"})
			service.probeRecoverAccount(context.Background(), acct)
			var wantProbes int32
			if mode == "probe_failed" {
				wantProbes = 1
			}
			if rotations.Load() != 1 || probes.Load() != wantProbes || acct.Hold == "" || acct.lastRecoveredAt != 0 {
				t.Fatalf("unexpected recovery: rotations=%d probes=%d hold=%q", rotations.Load(), probes.Load(), acct.Hold)
			}
		})
	}
}

func TestRecoveryCreditDeadline(t *testing.T) {
	grant := time.Date(2027, 1, 2, 8, 5, 0, 0, beijing)
	if got := nextCreditProbe(grant.Add(-time.Minute).UTC(), 1800, 5); got != grant.Unix() {
		t.Fatal("credit backoff crossed the daily grant window")
	}
	if got := nextCreditProbe(grant, 1800, 1); got != grant.Add(time.Hour).Unix() {
		t.Fatal("08:05 eligibility must not cause repeated immediate probes")
	}
	if got := nextCreditProbe(grant, 86400, 9); got != grant.Add(24*time.Hour).Unix() {
		t.Fatal("expected next Beijing day at 08:05")
	}
}

func TestRecoveryExclusiveAndRechecksTasks(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	service := setup(t, func(writer http.ResponseWriter, req *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		fmt.Fprint(writer, `{"available_points":100}`)
	})
	acct := service.accounts["one"]
	acct.Failures, acct.Reason = 2, "timeout"
	finished := make(chan *problem, 1)
	go func() { finished <- service.probeRecoverAccount(context.Background(), acct) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("probe did not start")
	}
	if issue := service.probeRecoverAccount(context.Background(), acct); issue == nil {
		t.Error("admitted simultaneous probe")
	}
	if _, issue := service.route(acct); issue == nil {
		t.Error("admitted ordinary traffic during recovery")
	}
	if err := service.change("tasks", acct, obj{"enabled": false}); err != nil {
		t.Error(err)
	}
	close(release)
	if issue := <-finished; issue == nil || acct.Failures != 2 || acct.Reason != "timeout" || calls.Load() != 1 || acct.recovery != nil {
		t.Fatal("stale probe overwrote account state")
	}
}

func recoveryIAMAccount(service *gateway) *account {
	acct := service.accounts["one"]
	claims := obj{"iss": strings.TrimPrefix(service.origin, "http://") + "/iam", "exp": time.Now().Unix() + 3600}
	acct.Access = "h." + base64.RawURLEncoding.EncodeToString(encode(claims)) + ".t"
	acct.confirmed = digest(acct.Access)
	return acct
}

func TestRecoveryIAMControl(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprint("reject_", reject), func(t *testing.T) {
			var confirms, probes atomic.Int32
			service := setup(t, func(writer http.ResponseWriter, req *http.Request) {
				switch {
				case strings.HasSuffix(req.URL.Path, "/balance"):
					if probes.Add(1) == 1 {
						fmt.Fprint(writer, `{"code":200901}`)
					} else {
						fmt.Fprint(writer, `{"available_points":12}`)
					}
				case strings.HasSuffix(req.URL.Path, "/iam/confirm"):
					confirms.Add(1)
					if reject {
						writer.WriteHeader(401)
						fmt.Fprint(writer, `{"code":200003}`)
					} else {
						fmt.Fprint(writer, `{"code":0}`)
					}
				default:
					t.Errorf("unexpected call after IAM confirmation: %s", req.URL.Path)
				}
			})
			acct := recoveryIAMAccount(service)
			_, issue := service.balance(context.Background(), acct)
			wantProbes := int32(2)
			if reject {
				wantProbes = 1
			}
			if (issue != nil) != reject || confirms.Load() != 1 || probes.Load() != wantProbes || !reject && acct.Failures != 0 {
				t.Fatalf("issue=%v confirms=%d probes=%d", issue, confirms.Load(), probes.Load())
			}
		})
	}
}

func TestRecoveryIAMReplay(t *testing.T) {
	for _, mode := range []string{"success", "stream", "repeated", "confirm_failed", "partial", "non_iam"} {
		t.Run(mode, func(t *testing.T) {
			var confirms, posts atomic.Int32
			var firstBody, firstToken, firstTurn string
			service := setup(t, func(writer http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case catalogPath:
					models(writer)
				case "/api/web/auth/v1/iam/confirm":
					confirms.Add(1)
					if mode == "confirm_failed" {
						fmt.Fprint(writer, `{"code":200901}`)
						return
					}
					fmt.Fprint(writer, `{"code":0}`)
				case chatPath:
					body, _ := io.ReadAll(req.Body)
					token, turn := req.Header.Get("Authorization"), req.Header.Get("X-Raccoon-Turn-ID")
					if posts.Add(1) == 1 {
						firstBody, firstToken, firstTurn = string(body), token, turn
					} else if string(body) != firstBody || token != firstToken || turn != firstTurn {
						t.Error("replay changed request identity")
					}
					if mode == "stream" {
						writer.Header().Set("Content-Type", "text/event-stream")
						if posts.Load() == 1 {
							fmt.Fprint(writer, "data: {\"error\":{\"code\":200901}}\n\n")
						} else {
							fmt.Fprint(writer, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
						}
					} else if mode == "partial" {
						writer.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprint(writer, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"error\":{\"code\":200901}}\n\n")
					} else if mode == "success" && posts.Load() == 2 {
						fmt.Fprint(writer, complete)
					} else {
						if mode == "repeated" {
							writer.WriteHeader(502)
						} else {
							writer.WriteHeader(401)
						}
						fmt.Fprint(writer, `{"error":{"code":200901}}`)
					}
				default:
					t.Errorf("unexpected call: %s", req.URL.Path)
				}
			})
			acct := service.accounts["one"]
			if mode != "non_iam" {
				recoveryIAMAccount(service)
			}
			payload := sample
			wantStatus, wantPosts, wantConfirms := 502, int32(2), int32(1)
			switch mode {
			case "stream":
				payload = strings.Replace(sample, "{", `{"stream":true,`, 1)
				wantStatus = 200
			case "partial":
				payload = strings.Replace(sample, "{", `{"stream":true,`, 1)
				wantStatus, wantPosts, wantConfirms = 200, 1, 0
			case "non_iam":
				wantPosts, wantConfirms = 1, 0
			case "confirm_failed":
				wantPosts = 1
			case "repeated":
				configureChatFailover(t, service, true, 2, true)
			case "success":
				wantStatus = 200
			}
			check(t, request(service, "/v1/chat/completions", payload), wantStatus)
			if posts.Load() != wantPosts || confirms.Load() != wantConfirms || acct.Hold != "" {
				t.Fatalf("posts=%d confirms=%d hold=%q", posts.Load(), confirms.Load(), acct.Hold)
			}
		})
	}
}

func TestRecoveryAdminAndSchedule(t *testing.T) {
	var probes atomic.Int32
	service := setup(t, func(writer http.ResponseWriter, req *http.Request) {
		if !strings.HasSuffix(req.URL.Path, "/balance") {
			t.Errorf("unexpected request: %s", req.URL.Path)
		}
		probes.Add(1)
		fmt.Fprint(writer, `{"available_points":15}`)
	})
	acct := service.accounts["one"]
	acct.Hold, acct.Reserve = "credits", 15
	service.maintain(context.Background(), maintenance{acct, "recovery"})
	service.maintain(context.Background(), maintenance{acct, "recovery"})
	view := object(list(decoded(t, request(service, "/admin/accounts", nil))["accounts"])[0])
	if probes.Load() != 1 || acct.Hold != "credits" || number(view["next_recovery_at"]) <= float64(time.Now().Unix()) || number(view["recovery_attempts"]) != 1 {
		t.Fatalf("reserve or backoff ignored: calls=%d, next=%v", probes.Load(), view["next_recovery_at"])
	}
	schedule := func() obj {
		return object(decoded(t, request(service, "/admin/jobs", nil))["schedule"])
	}
	initial := schedule()
	task := object(object(initial["tasks"])["recovery"])
	if task["enabled"] != true || number(task["interval_seconds"]) != 300 || task["last_run_at"] == nil || task["next_run_at"] == nil || number(initial["credit_probe_interval_seconds"]) != 1800 || number(initial["recovery_max_auth_attempts"]) != 3 {
		t.Fatalf("invalid recovery schedule: %v", task)
	}
	for _, bad := range []obj{{"recovery_interval_seconds": 29}, {"credit_probe_interval_seconds": 59}, {"recovery_max_auth_attempts": -1}, {"recovery_max_auth_attempts": 11}, {"recovery_interval_seconds": 86401}, {"credit_probe_interval_seconds": 86401}} {
		check(t, request(service, "/admin/settings", obj{"raccoon": bad}), 400)
	}
	service.maintLast = map[string]time.Time{"recovery": time.Unix(1000, 0)}
	check(t, request(service, "/admin/settings", obj{"raccoon": obj{"recovery_interval_seconds": 0, "credit_probe_interval_seconds": 0, "recovery_max_auth_attempts": 0}}), 200)
	defaults := schedule()
	task = object(object(defaults["tasks"])["recovery"])
	if number(task["next_run_at"]) != 1300 || number(task["last_run_at"]) != 1000 || number(defaults["credit_probe_interval_seconds"]) != 1800 || number(defaults["recovery_max_auth_attempts"]) != 3 {
		t.Fatalf("zero settings should restore effective defaults: %v", defaults)
	}
	settings := obj{"auto_recovery_enabled": false, "recovery_interval_seconds": 30, "credit_probe_interval_seconds": 60, "recovery_max_auth_attempts": 2}
	check(t, request(service, "/admin/settings", obj{"raccoon": settings}), 200)
	task = object(object(schedule()["tasks"])["recovery"])
	if task["enabled"] != false || number(task["interval_seconds"]) != 30 {
		t.Fatal("updated schedule ignored")
	}
	acct.Reserve = 14
	path := "/admin/accounts/probe-recover"
	check(t, request(service, path, obj{}), 400)
	if result := decoded(t, request(service, path, obj{"uid": "one"})); result["ok"] != true || acct.Hold != "" || probes.Load() != 2 {
		t.Fatalf("manual probe did not run immediately: %v", result)
	}
	view = object(list(decoded(t, request(service, "/admin/accounts", nil))["accounts"])[0])
	if number(view["last_recovered_at"]) == 0 || number(view["recovery_attempts"]) != 0 || number(view["next_recovery_at"]) != 0 {
		t.Fatal("recovery metadata not updated")
	}
	if _, err := service.importOne(obj{"uid": "two", "access_token": "another"}); err != nil {
		t.Fatal(err)
	}
	acct.Failures = 1
	service.accounts["two"].Hold = "review"
	service.maintain(context.Background(), maintenance{acct, "recovery"})
	if probes.Load() != 2 {
		t.Fatal("disabled schedule probed")
	}
	batch := decoded(t, request(service, path, obj{"uids": []string{"two", "one"}}))
	if len(list(batch["results"])) != 2 || batch["ok"] != false || probes.Load() != 3 || acct.Failures != 0 || service.accounts["two"].Hold != "review" {
		t.Fatalf("unexpected batch: %v", batch)
	}
	acct.storageError = true
	check(t, request(service, "/admin/jobs/start", obj{"action": "probe-recover", "uids": []string{"one"}}), 200)
	deadline := time.Now().Add(3 * time.Second)
	for {
		jobs := list(decoded(t, request(service, "/admin/jobs", nil))["jobs"])
		if object(jobs[0])["state"] == "completed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recovery job did not complete", jobs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if acct.storageError || probes.Load() != 3 || !strings.Contains(check(t, request(service, "/admin/risks", nil), 200), `"code":"storage"`) {
		t.Fatal("storage retry should be local and audited")
	}
}

func TestRecoveryCreditMaintenanceGates(t *testing.T) {
	service := localAccounts(t)
	service.cfg.Config.AutoClaim = true
	acct := service.accounts["one"]
	acct.Hold = "credits"
	now := time.Now()
	for _, job := range []string{"credits", "checkin", "recovery"} {
		for _, block := range []*int64{&acct.Until, &acct.RateUntil} {
			*block = now.Unix() + 60
			if service.maintenanceDueLocked(maintenance{acct, job}, now) {
				t.Errorf("%s ignored cooldown", job)
			}
			*block = 0
		}
		acct.pending = digest(acct.Refresh)
		if service.maintenanceDueLocked(maintenance{acct, job}, now) {
			t.Errorf("%s accepted an uncertain rotation", job)
		}
		acct.pending = ""
	}
	for _, job := range []string{"models", "keepalive"} {
		if service.maintenanceDueLocked(maintenance{acct, job}, now) {
			t.Errorf("%s bypassed credit hold", job)
		}
	}
}

func TestRecoveryCreditMaintenance(t *testing.T) {
	for _, job := range []string{"credits", "recovery", "checkin"} {
		t.Run(job, func(t *testing.T) {
			var calls atomic.Int32
			gateway := setup(t, func(writer http.ResponseWriter, req *http.Request) {
				switch {
				case strings.HasSuffix(req.URL.Path, "/balance"):
					calls.Add(1)
					fmt.Fprint(writer, `{"data":{"available_points":11}}`)
				case strings.HasSuffix(req.URL.Path, "/bills") && job == "checkin":
					fmt.Fprintf(writer, `{"data":{"items":[{"biz_type":"daily_grant","points":11,"created_at":%q}]}}`, time.Now().In(beijing).Format(time.DateOnly))
				default:
					t.Errorf("unexpected call %s", req.URL.Path)
				}
			})
			gateway.cfg.Config.AutoClaim = job != "recovery"
			gateway.cfg.Config.CheckinAuto = job == "checkin"
			acct := gateway.accounts["one"]
			acct.Hold, acct.Reserve, acct.Failures, acct.Reason = "credits", 10, 1, "14018"
			gateway.maintain(context.Background(), maintenance{acct, job})
			if calls.Load() != 1 || acct.Hold != "" || acct.Reason != "" || acct.Failures != 0 || number(acct.Balance["available_points"]) != 11 {
				t.Fatalf("calls=%d hold=%q reason=%q balance=%v", calls.Load(), acct.Hold, acct.Reason, acct.Balance)
			}
			if job == "checkin" && acct.Claim != "claimed" {
				t.Fatal("daily grant was not verified")
			}
		})
	}
}

func TestManualProbeStateExplainsEligibility(t *testing.T) {
	g := localAccounts(t)
	a := g.accounts["one"]
	checkState := func(reason string) {
		t.Helper()
		row := public(a, g.config())
		if row["can_probe_recover"] != (reason == "") || str(row["probe_block_reason"]) != reason {
			t.Fatalf("probe eligible=%v reason=%v, want reason %q", row["can_probe_recover"], row["probe_block_reason"], reason)
		}
	}
	checkState("not_recoverable")
	a.Hold, a.Reason = "review", "200114"
	checkState("review_required")
	a.Hold, a.Reason = "login", "invalid_refresh"
	checkState("login_required")
	a.Reason = "refresh_uncertain"
	checkState("refresh_uncertain")
	a.Reason, a.recoveryAttempts = "auth", defaultRecoveryAttempts
	checkState("recovery_exhausted")
	a.Hold, a.Reason, a.nextRecoveryAt = "credits", "", time.Now().Unix()+600
	checkState("") // Manual probes need not wait for the scheduled scan.
}
