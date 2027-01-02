package gateway

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"
)

func parseCatalog(data obj) map[string]obj {
	out := map[string]obj{}
	for _, cat := range append(slices.Clone(list(data["categories"])), data) {
		for _, raw := range list(object(cat)["models"]) {
			m := object(raw)
			id := first(m, "model_name", "name", "id")
			if id == "" {
				continue
			}
			x := maps.Clone(m)
			x["id"] = id
			x["object"] = "model"
			x["owned_by"] = "raccoon"
			for _, k := range []string{"context_window", "max_tokens"} {
				if x[k] == nil {
					if v := object(m["params"])[k]; v != nil {
						x[k] = v
					}
				}
			}
			out[strings.ToLower(id)] = x
		}
	}
	return out
}

// Caller holds g.mu. Only the catalog is unavailable, not the account.
func (a *account) catalogDeniedUntil(cfg Config) int64 {
	if p := a.catalogErr; p != nil && p.Code == "catalog_denied" && cfg.ModelDeniedCooldown > 0 {
		return a.catalogFinished.Add(time.Second-time.Nanosecond).Unix() + min(p.Wait, int64(cfg.ModelDeniedCooldown))
	}
	return 0
}

func (g *gateway) catalog(ctx context.Context, a *account, force bool) (map[string]obj, *problem) {
	started := time.Now()
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	g.mu.Lock()
	if g.cfg.Config.Stop {
		m, at, ttl, key := a.models, a.fetched, g.cfg.Config.TTL, g.cacheKeyLocked(a)
		g.mu.Unlock()
		if !force && len(m) > 0 {
			catalogSource(ctx, a.UID, "memory", at, ttl)
			return m, nil
		}
		if _, admin := ctx.Value(catalogViewKey{}).(obj); admin && !force {
			s := g.snapshot(a.UID, "catalog", key)
			g.mu.Lock()
			valid := g.accounts[a.UID] == a && g.cfg.Config.Stop && g.cacheKeyLocked(a) == key
			g.mu.Unlock()
			if valid && len(s.Models) > 0 {
				catalogSource(ctx, a.UID, "disk", time.Unix(s.At, 0), ttl)
				return s.Models, nil
			}
			catalogSource(ctx, a.UID, "missing", time.Time{}, ttl)
		}
		return nil, localFailure(503, "outbound_stopped", "出站已停止，无可用缓存")
	}
	now := time.Now().Unix()
	if p := a.blocked(now, false); p != nil {
		g.mu.Unlock()
		return nil, p
	}
	if until := a.catalogDeniedUntil(g.cfg.Config); until > now {
		blocked := *a.catalogErr
		blocked.Local, blocked.Wait = true, until-now
		g.mu.Unlock()
		return nil, &blocked
	}
	if a.catalogFinished.After(started) && a.catalogErr != nil {
		copy := *a.catalogErr
		copy.Handled = true
		g.mu.Unlock()
		return nil, &copy
	}
	if len(a.models) > 0 && (a.fetched.After(started) || !force && time.Since(a.fetched) < seconds(g.cfg.Config.TTL)) {
		m := a.models
		catalogSource(ctx, a.UID, "memory", a.fetched, g.cfg.Config.TTL)
		g.mu.Unlock()
		return m, nil
	}
	version := a.version
	g.mu.Unlock()
	data, p := g.control(ctx, a, g.llm+"/model_catalog", nil)
	m := parseCatalog(data)
	if p == nil && len(m) == 0 {
		p = fail(503, "catalog_unavailable", "empty model catalog")
	}
	if p != nil {
		g.penalize(a, p)
		g.mu.Lock()
		if a.version == version && (p.Code == "catalog_denied" || ctx.Err() == nil && p.Status != 499) {
			copy := *p
			a.catalogFinished = time.Now()
			a.catalogErr = &copy
			if p.Code == "catalog_denied" {
				// Even a forced refresh of a fresh catalog must revoke it for routing.
				a.models, a.fetched = nil, time.Time{}
			}
		}
		g.mu.Unlock()
		return nil, p
	}
	g.mu.Lock()
	if a.version != version || g.accounts[a.UID] != a {
		g.mu.Unlock()
		return nil, fail(409, "changed", "account changed")
	}
	a.models = m
	a.fetched = time.Now()
	a.catalogFinished = a.fetched
	a.catalogErr = nil
	s := snapshot{Key: g.cacheKeyLocked(a), At: a.fetched.Unix(), Models: m}
	catalogSource(ctx, a.UID, "upstream", a.fetched, g.cfg.Config.TTL)
	g.mu.Unlock()
	g.saveSnapshot(a.UID, "catalog", s)
	return m, nil
}
func alias(id string, aliases map[string]string) string {
	target, _, _ := matchAlias(id, aliases)
	return target
}

// Return the rule from the same lookup that picks the upstream target.
func matchAlias(id string, aliases map[string]string) (target, rule, kind string) {
	if id == "" {
		return defaultModel, "", "default"
	}
	if id == defaultAlias {
		return defaultModel, id, "builtin"
	}
	target, kind = id, "direct"
	if v := aliases[id]; v != "" {
		target, rule, kind = v, id, "exact"
	} else {
		best := -1
		lower := strings.ToLower(id)
		for k, v := range aliases {
			prefix, wild := strings.CutSuffix(k, "*")
			if wild && (len(prefix) > best || len(prefix) == best && k < rule) && strings.HasPrefix(lower, strings.ToLower(prefix)) {
				target, rule, kind = v, k, "wildcard"
				best = len(prefix)
			}
		}
	}
	if target == defaultAlias {
		target = defaultModel
	}
	return target, rule, kind
}
func resolve(id string, m map[string]obj) string {
	k := strings.ToLower(id)
	if x := m[k]; x != nil {
		return str(x["id"])
	}
	if k == defaultModel {
		return defaultModel
	}
	if !strings.HasSuffix(k, "-p") {
		k += "-p"
	} else {
		k = strings.TrimSuffix(k, "-p")
	}
	return str(m[k]["id"])
}
func isPoolStopProblem(p *problem) bool {
	if p == nil {
		return false
	}
	switch p.Code {
	case "outbound_stopped", "budget_storage", "paused":
		return true
	case "global_rpm", "global_hourly", "global_daily", "global_busy":
		return p.Status == 429
	}
	return restricted(p.Code) || p.Status == 429 && !p.Local
}

func (g *gateway) mergedCatalog(ctx context.Context, force bool, c Config) (map[string]obj, *problem) {
	all := map[string]obj{}
	available := false
	var last *problem
	for _, a := range g.all() {
		if ctx.Err() != nil {
			return nil, netProblem(ctx.Err())
		}
		if _, p := g.route(a); p != nil {
			if isPoolStopProblem(p) {
				return nil, p
			}
			last = p
			continue
		}
		cat, p := g.catalog(ctx, a, force)
		if p != nil {
			g.penalize(a, p)
			if view, ok := ctx.Value(catalogViewKey{}).(obj); ok && p.Code == "catalog_denied" {
				view[a.UID] = obj{"error": p.Code, "retry_after": p.Wait}
			}
			if isPoolStopProblem(p) && (force || p.Code != "outbound_stopped") {
				return nil, p
			}
			last = p
			continue
		}
		available = true
		for k, m := range cat {
			if c.Hidden || m["visible"] != false {
				all[k] = m
			}
		}
	}
	if !available {
		if last != nil {
			return nil, last
		}
		return nil, fail(503, "catalog_unavailable", "no account with a usable catalog")
	}
	if all[defaultModel] == nil && c.Hidden {
		all[defaultModel] = obj{"object": "model", "id": defaultModel, "owned_by": "raccoon", "context_window": 180000, "max_tokens": 80000, "fallback": true}
	}
	return all, nil
}

// As in prepareChat and acquire, expand a single alias and resolve its target
// against real catalog entries. Synthetic aliases must never become targets.
func catalogEntry(id string, c Config, catalog map[string]obj) obj {
	actual := resolve(alias(id, c.Aliases), catalog)
	m := catalog[strings.ToLower(actual)]
	if m == nil || strings.EqualFold(id, actual) {
		return m
	}
	return obj{"id": id, "object": "model", "owned_by": "raccoon", "alias_of": actual}
}

func isModelDisabled(disabled []string, ids ...string) bool {
	if len(disabled) == 0 {
		return false
	}
	for _, id := range ids {
		id = modelKey(id)
		if id == "" {
			continue
		}
		for _, b := range disabled {
			if modelKey(b) == id {
				return true
			}
		}
	}
	return false
}

func (g *gateway) models(ctx context.Context, force bool) ([]obj, *problem) {
	c := g.config()
	_, isAdmin := ctx.Value(catalogViewKey{}).(obj)
	catalog, p := g.mergedCatalog(ctx, force, c)
	if p != nil {
		return nil, p
	}
	all := make(map[string]obj, len(catalog)+len(c.Aliases))
	for key, m := range catalog {
		if entry := catalogEntry(str(m["id"]), c, catalog); entry != nil {
			all[key] = entry
		}
	}
	for id := range c.Aliases {
		if !strings.Contains(id, "*") {
			if entry := catalogEntry(id, c, catalog); entry != nil {
				all[id] = entry
			}
		}
	}
	if c.Images {
		for _, id := range images {
			all[id] = obj{"id": id, "object": "model", "owned_by": "raccoon", "is_image": true}
		}
	}
	out := []obj{}
	for _, id := range slices.Sorted(maps.Keys(all)) {
		entry := all[id]
		disabled := isModelDisabled(c.DisabledModels, str(entry["id"]), str(entry["alias_of"]))
		if disabled && !isAdmin {
			continue
		}
		if isAdmin {
			entry = maps.Clone(entry)
			entry["disabled"] = disabled
		}
		out = append(out, entry)
	}
	return out, nil
}

func (g *gateway) model(ctx context.Context, requested string) (obj, *problem) {
	requested = strings.TrimSpace(requested)
	if requested == "" || strings.Contains(requested, "/") {
		return nil, fail(404, "model_not_found", "model not found")
	}
	c := g.config()
	if isModelDisabled(c.DisabledModels, requested) {
		return nil, fail(404, "model_not_found", "model not found")
	}
	catalog, p := g.mergedCatalog(ctx, false, c)
	if p != nil {
		return nil, p
	}
	m := catalogEntry(requested, c, catalog)
	if c.Images && slices.Contains(images, strings.ToLower(requested)) {
		m = obj{"owned_by": "raccoon", "is_image": true}
	}
	if m == nil || isModelDisabled(c.DisabledModels, requested, str(m["id"]), str(m["alias_of"])) {
		return nil, fail(404, "model_not_found", "model not found")
	}
	// Advertise both OpenAI and Anthropic fields without mutating the cache.
	out := maps.Clone(m)
	out["id"] = requested
	out["object"] = "model"
	out["type"] = "model"
	if str(out["display_name"]) == "" {
		out["display_name"] = requested
	}
	return out, nil
}

func (g *gateway) candidates(session string, models ...string) []*account {
	g.mu.Lock()
	defer g.mu.Unlock()
	model := ""
	if len(models) > 0 {
		model = models[0]
	}
	out, _ := g.candidatesLocked(session, model, nil)
	return out
}

// A request holds one global slot through queueing, retries and the entire response.
// Changing the limit does not replace counters or interrupt admitted requests.
func (g *gateway) enterInference() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inflight >= g.cfg.Config.GlobalConcurrent {
		return false
	}
	g.inflight++
	return true
}

func (g *gateway) leaveInference() {
	g.mu.Lock()
	g.inflight--
	g.mu.Unlock()
}

func (a *account) concurrencyLimit(c Config) int {
	if a.Concurrent > 0 {
		return a.Concurrent
	}
	return c.Concurrent
}

func (g *gateway) acquire(ctx context.Context, x *call, previous *problem) (*account, string, *problem) {
	id, session, image, units := x.model, x.session, x.image, x.count
	cfg := g.config()
	if isModelDisabled(cfg.DisabledModels, x.clientModel, id) {
		return nil, "", fail(403, "model_disabled", "model disabled")
	}
	stop := time.Now().Add(seconds(cfg.Busy))
	for {
		if ctx.Err() != nil {
			return nil, "", netProblem(ctx.Err())
		}
		g.mu.Lock()
		if g.cfg.Config.Stop {
			g.mu.Unlock()
			return nil, "", localFailure(503, "outbound_stopped", "所有出站请求已停止")
		}
		if g.capacityChanged == nil {
			g.capacityChanged = make(chan struct{})
		}
		changed := g.capacityChanged
		candidates, last := g.candidatesLocked(session, id, x.excluded)
		g.mu.Unlock()
		busy, unknown, missing := false, false, false
		for _, a := range candidates {
			if ctx.Err() != nil {
				return nil, "", netProblem(ctx.Err())
			}
			if previous != nil && !x.canFailover(g.config()) {
				return nil, "", previous
			}
			g.mu.Lock()
			if g.cfg.Config.Stop {
				g.mu.Unlock()
				return nil, "", localFailure(503, "outbound_stopped", "所有出站请求已停止")
			}
			pre := a.blocked(time.Now().Unix(), false)
			if pre == nil {
				pre = g.quotaLocked(a, time.Now())
			}
			if pre == nil && (a.atCapacity(g.cfg.Config, false) || a.busy >= a.concurrencyLimit(g.cfg.Config)) {
				g.mu.Unlock()
				busy = true
				continue
			}
			g.mu.Unlock()
			if pre != nil {
				if isPoolStopProblem(pre) {
					return nil, "", pre
				}
				last = pre
				continue
			}
			model := id
			if !image {
				m, p := g.catalog(ctx, a, false)
				if p != nil {
					if isPoolStopProblem(p) {
						return nil, "", p
					}
					if p.Local || p.Status < 500 {
						last = p
					} else {
						missing = true
					}
					continue
				}
				model = resolve(id, m)
				if model == "" {
					unknown = true
					continue
				}
				if isModelDisabled(g.config().DisabledModels, x.clientModel, id, model) {
					return nil, "", fail(403, "model_disabled", "model disabled")
				}
				// Catalog lookup may have blocked long enough to commit a heartbeat
				// or for an administrator to disable further retries.
				if previous != nil && !x.canFailover(g.config()) {
					return nil, "", previous
				}
			}
			g.mu.Lock()
			now := time.Now()
			if g.accounts[a.UID] != a || (!image && a.models == nil) {
				last = localFailure(409, "changed", "账号已变更")
				g.mu.Unlock()
				continue
			}
			if issue := a.blocked(now.Unix(), false); issue != nil {
				last = issue
				g.mu.Unlock()
				continue
			}
			if a.modelCoolingLocked(model, now) {
				last = rateError("model_cooldown", a.modelCooldowns[modelKey(model)]-now.Unix())
				g.mu.Unlock()
				continue
			}
			if isModelDisabled(a.Block, model) {
				last = fail(403, "model_disabled", "model disabled for account")
				g.mu.Unlock()
				continue
			}
			cost := 0.0
			if image {
				cost = g.cfg.Config.ImageCost * float64(units)
			}
			available := number(a.Balance["available_points"]) - a.imagePending
			if (a.Reserve > 0 && a.Balance == nil) || (a.Reserve+cost > 0 && a.Balance != nil && (available < a.Reserve+cost || available <= a.Reserve)) {
				last = fail(402, "credits", "account credit reserve reached")
				g.mu.Unlock()
				continue
			}
			for len(a.calls) > 0 && time.Since(a.calls[0]) >= time.Hour {
				a.calls = a.calls[1:]
			}
			if cfg.Hourly > 0 && len(a.calls)+a.busy >= cfg.Hourly {
				last = rateError("hourly_budget", 1)
				if len(a.calls) > 0 {
					last.Wait = max(1, a.calls[0].Unix()+3600-time.Now().Unix())
				}
				g.mu.Unlock()
				continue
			}
			if a.busy >= a.concurrencyLimit(g.cfg.Config) || a.atCapacity(g.cfg.Config, false) {
				busy = true
				g.mu.Unlock()
				continue
			}
			if issue := g.reserveModelLocked(x, model, now); issue != nil {
				g.mu.Unlock()
				if issue.Code == "model_busy" {
					busy = true
					break
				}
				return nil, "", issue
			}
			if cost > 0 && a.Balance != nil {
				x.imageCharge = cost
				a.imagePending += cost
				a.imageReservations++
				a.imageVersion++
			}
			a.busy++
			a.picks++
			if session != "" {
				g.rememberSessionLocked(session, a.UID, now)
			}
			g.mu.Unlock()
			return a, model, nil
		}
		if busy {
			remaining := time.Until(stop)
			if remaining <= 0 {
				return nil, "", rateError("busy", 1)
			}
			timer := time.NewTimer(min(remaining, 250*time.Millisecond))
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, "", netProblem(ctx.Err())
			case <-changed:
				timer.Stop()
			case <-timer.C:
				if !time.Now().Before(stop) {
					return nil, "", rateError("busy", 1)
				}
			}
			continue
		}
		if last != nil {
			return nil, "", last
		}
		if missing {
			return nil, "", fail(503, "catalog_unavailable", "model catalog unavailable, inference blocked")
		}
		if unknown {
			return nil, "", fail(400, "model_not_found", "unknown model: "+id)
		}
		return nil, "", fail(503, "no_accounts", "no available account or proxy")
	}
}
func (g *gateway) rememberSessionLocked(session, uid string, now time.Time) {
	const capacity = 8192
	if _, exists := g.sticky[session]; !exists && len(g.sticky) >= capacity {
		if now.Sub(g.stickySweepAt) < time.Minute {
			return
		}
		g.stickySweepAt = now
		var oldest string
		for key, entry := range g.sticky {
			if !entry.until.After(now) {
				delete(g.sticky, key)
			} else if oldest == "" || entry.until.Before(g.sticky[oldest].until) {
				oldest = key
			}
		}
		if len(g.sticky) >= capacity {
			delete(g.sticky, oldest)
		}
	}
	g.sticky[session] = affinity{uid, now.Add(2 * time.Hour)}
}

func (g *gateway) release(a *account, x *call, p *problem) {
	if p != nil {
		g.penalizeModel(a, x.model, p)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	a.busy--
	g.releaseModelLocked(x, p != nil && !x.modelSubmitted)
	g.signalCapacityLocked()
	if p == nil {
		now := time.Now()
		key := modelKey(x.model)
		if until := a.modelCooldowns[key]; until != 0 && until <= now.Unix() {
			delete(a.modelCooldowns, key)
		}
		if x.modelStart.After(a.lastModelLimit) {
			a.rateErrCount = 0
		}
		a.lastUsed = now
		a.calls = append(a.calls, now)
		if a.Hold == "" && !a.storageError && a.Until <= now.Unix() && a.Failures != 0 {
			d := a.Account
			d.Failures = 0
			d.Reason = ""
			d.Until = 0
			_ = g.saveLocked(a, d)
		}
	}
}
