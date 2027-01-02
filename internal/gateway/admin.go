package gateway

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

func masked(s Settings) Settings {
	s.Slots = slices.Clone(s.Slots)
	if s.Config.Webhook != "" {
		s.Config.Webhook = "***"
	}
	for i, v := range s.Slots {
		s.Slots[i].URL = maskProxyURLString(v.URL)
	}
	return s
}
func cloneAdminData(value any) any {
	switch data := value.(type) {
	case obj:
		out := maps.Clone(data)
		for key, item := range data {
			out[key] = cloneAdminData(item)
		}
		return out
	case []obj:
		out := slices.Clone(data)
		for index, item := range data {
			out[index] = cloneAdminData(item).(obj)
		}
		return out
	case []any:
		out := slices.Clone(data)
		for index, item := range data {
			out[index] = cloneAdminData(item)
		}
		return out
	default:
		return value
	}
}
func redactPublicSecrets(v any) {
	switch x := v.(type) {
	case obj:
		for key, value := range x {
			lower := strings.ToLower(key)
			if lower == "access_token" || lower == "accesstoken" || lower == "refresh_token" || lower == "refreshtoken" || lower == "password" {
				delete(x, key)
				continue
			}
			redactPublicSecrets(value)
		}
	case []obj:
		for _, item := range x {
			redactPublicSecrets(item)
		}
	case []any:
		for _, item := range x {
			redactPublicSecrets(item)
		}
	}
}
func public(a *account, cfg Config) obj {
	d := a.Account
	d.Access = ""
	d.Refresh = ""
	d.Office, d.Phone, d.JetRef = "", "", ""
	var m obj
	_ = decode(encode(d), &m)
	redactPublicSecrets(m)
	delete(m, "access_token")
	if wallet := walletSummary(d.Balance); wallet != nil {
		m["wallet"] = wallet
		if expiry := object(object(m["balance"])["earliest_expiry"]); expiry != nil {
			m["earliest_expiry"] = expiry
		}
	}
	if d.DeviceState != "" {
		m["device_state"] = d.DeviceState
	}
	m["inflight"] = a.busy
	m["effective_max_concurrent"] = a.concurrencyLimit(cfg)
	m["enabled"] = !a.Disabled
	m["tasks_enabled"] = !a.TasksOff
	m["can_refresh"] = a.Refresh != "" && a.pending == ""
	m["refresh_uncertain"] = a.pending != ""
	m["refresh_uncertain_at"] = a.pendingAt
	m["recovery_attempts"] = a.recoveryAttempts
	m["next_recovery_at"] = a.nextRecoveryAt
	m["last_recovered_at"] = a.lastRecoveredAt
	now := time.Now()
	issue := a.probeIssue(cfg, now.Unix(), true)
	m["can_probe_recover"] = issue == nil
	if issue != nil {
		m["probe_block_reason"] = issue.Code
	}
	m["models"] = len(a.models)
	if until := a.catalogDeniedUntil(cfg); until > now.Unix() {
		m["catalog_denied_until"] = until
	}
	cooldowns := make(map[string]int64)
	for model, until := range a.modelCooldowns {
		if until > now.Unix() {
			cooldowns[model] = until
		}
	}
	m["model_cooldowns"] = cooldowns
	m["recent_429"] = a.recent429Count(now)
	m["calls_hour"] = 0
	n := 0
	for _, t := range a.calls {
		if time.Since(t) < time.Hour {
			n++
		}
	}
	m["calls_hour"] = n
	return m
}
func (g *gateway) state() obj {
	all := g.all()
	usageSum := g.usageSummary()
	g.auditMu.Lock()
	auditError := g.auditError
	g.auditMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	accounts := []obj{}
	for _, a := range all {
		m := public(a, g.cfg.Config)
		m["usage"] = g.countLocked(a.UID, time.Now()).view()
		m["effective_rpm"], m["effective_daily_limit"] = a.rates(g.cfg.Config)
		m["storage_error"] = a.storageError
		m["active_requests"] = a.active
		if p := g.quotaLocked(a, time.Now()); p != nil {
			m["quota_block"] = p.Code
		}
		accounts = append(accounts, m)
	}
	stats := map[string]metric{}
	for id, v := range g.stats {
		stats[id] = *v
	}
	cfg := masked(g.cfg)
	return obj{
		"ok": true, "api_key": g.key, "accounts": accounts, "settings": cfg, "raccoon": cfg.Config,
		"proxy_slots": cfg.Slots, "upstream_http": stats, "enabled": cfg.Config.Enabled,
		"request_usage": g.countLocked("", time.Now()).view(), "usage_summary": usageSum, "active_requests": g.active, "budget_error": g.budgetError, "audit_error": auditError,
		"default_model": defaultModel, "global_inflight": g.inflight, "max_handlers": cap(g.handlers),
	}
}
func normalizeModelList(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, item := range raw {
		id := strings.TrimSpace(item)
		if id == "" {
			continue
		}
		k := strings.ToLower(id)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, id)
	}
	return out
}
func markModelDisabled(model obj, target string, disabled []string) {
	id := str(model["id"])
	model["disabled"] = isModelDisabled(disabled, id)
	delete(model, "disabled_by_target")
	delete(model, "disabled_via")
	if target != "" && !strings.EqualFold(id, target) && isModelDisabled(disabled, target) {
		model["disabled_by_target"] = true
		model["disabled_via"] = target
		model["disabled"] = true
	}
}
func (g *gateway) adminModels(ctx context.Context, view obj, force bool) ([]obj, *problem) {
	models, issue := g.models(context.WithValue(ctx, catalogViewKey{}, view), force)
	models = cloneAdminData(models).([]obj)
	redactPublicSecrets(models)
	disabled := g.config().DisabledModels
	for _, model := range models {
		markModelDisabled(model, str(model["alias_of"]), disabled)
	}
	return models, issue
}
func (g *gateway) toggleModel(m obj) (obj, error) {
	id := strings.TrimSpace(str(m["id"]))
	if id == "" {
		return nil, errors.New("model id required")
	}
	enabled, ok := m["enabled"].(bool)
	if !ok {
		return nil, errors.New("enabled boolean required")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.cfg
	s.Config.Extra = slices.Clone(s.Config.Extra)
	s.Config.Aliases = maps.Clone(s.Config.Aliases)
	s.Slots = slices.Clone(s.Slots)
	next := make([]string, 0, len(s.Config.DisabledModels)+1)
	baseID := strings.TrimSuffix(id, "-p")
	for _, item := range s.Config.DisabledModels {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		match := strings.EqualFold(trimmed, id) || strings.EqualFold(strings.TrimSuffix(trimmed, "-p"), baseID)
		if enabled && match {
			continue
		}
		next = append(next, trimmed)
	}
	if !enabled && !isModelDisabled(next, id) {
		next = append(next, id)
	}
	s.Config.DisabledModels = normalizeModelList(next)
	if err := g.commitSettingsLocked(s, nil, nil); err != nil {
		return nil, err
	}
	g.cfg = s
	result := obj{"ok": true, "id": id, "disabled_models": slices.Clone(s.Config.DisabledModels)}
	markModelDisabled(result, alias(id, s.Config.Aliases), s.Config.DisabledModels)
	result["enabled"] = result["disabled"] != true
	return result, nil
}
func (g *gateway) settings(m obj) error {
	g.mu.Lock()
	prevLogMax := g.cfg.Config.LogMaxEntries
	prevStop := g.cfg.Config.Stop
	defer func() {
		c := g.cfg.Config
		g.mu.Unlock()
		// Never acquire rs.mu, g.journal, or g.auditMu while holding g.mu.
		if c.Stop != prevStop {
			g.audit(obj{"event": "outbound", "stopped": c.Stop})
		}
		if c.LogMaxEntries != prevLogMax {
			g.trimUsageToLimit()
			g.trimAuditToLimit()
			g.syncFeihuLogLimit()
		}
		if c.Stop || !c.Enabled {
			rs := g.feihuState()
			rs.mu.Lock()
			current := g.config()
			if rs.cancel != nil && (current.Stop || !current.Enabled && rs.automatic) {
				rs.cancel()
			}
			rs.mu.Unlock()
		}
	}()
	s := g.cfg
	s.Config.Extra = slices.Clone(s.Config.Extra)
	s.Config.Aliases = maps.Clone(s.Config.Aliases)
	s.Config.DisabledModels = slices.Clone(s.Config.DisabledModels)
	s.Config.ActivityUIDs = slices.Clone(s.Config.ActivityUIDs)
	s.Slots = nil
	_, hasConfig := m["raccoon"]
	_, hasSlots := m["proxy_slots"]
	if !hasConfig && !hasSlots {
		m = obj{"raccoon": m}
	}
	if err := checkSettingsKeys(m); err != nil {
		return err
	}
	if object(m["raccoon"])["model_aliases"] != nil {
		s.Config.Aliases = nil
	}
	if _, ok := object(m["raccoon"])["model_limits"]; ok {
		s.Config.ModelLimits = nil
	}
	if e := decode(encode(m), &s); e != nil {
		return errors.New("invalid settings")
	}
	patch := object(m["raccoon"])
	if patch["chat_failover_retries"] != nil && patch["chat_failover_429_retries"] == nil {
		s.Config.FailoverMaxRetries = s.Config.FailoverRetries
	}
	s.Config.DisabledModels = normalizeModelList(s.Config.DisabledModels)
	if _, ok := m["proxy_slots"]; !ok {
		s.Slots = slices.Clone(g.cfg.Slots)
	}
	if s.Config.Webhook == "***" {
		s.Config.Webhook = g.cfg.Config.Webhook
	}
	old := masked(g.cfg)
	for i, p := range s.Slots {
		for j, v := range old.Slots {
			if p.ID == v.ID && p.URL == v.URL {
				s.Slots[i].URL = g.cfg.Slots[j].URL
			}
		}
	}
	s.Config.ActivityUIDs = normalizeActivityIDs(s.Config.ActivityUIDs)
	activityIDs := s.Config.activityIDs()
	if !slices.Equal(activityIDs, g.cfg.Config.activityIDs()) {
		s.Config.AutoDraw = object(m["raccoon"])["activity_auto_draw"] == true
		s.Config.ActivityAutoDrawAll = object(m["raccoon"])["activity_auto_draw_all"] == true
	}
	for _, uid := range activityIDs {
		if g.accounts[uid] == nil && !g.cfg.Config.hasActivityUID(uid) {
			return errors.New("unknown activity account")
		}
	}
	if e := s.validate(); e != nil {
		return e
	}
	counts := map[string]int{}
	ids := []string{}
	for _, a := range g.accounts {
		if a.Slot == "" && len(s.Slots) > 0 {
			ids = append(ids, a.UID)
			continue
		}
		if a.Slot != "" {
			if !slices.ContainsFunc(s.Slots, func(p Slot) bool { return p.ID == a.Slot }) {
				return errors.New("reassign accounts before removing a bound proxy")
			}
			if !a.Disabled {
				counts[a.Slot]++
			}
		}
	}
	for _, p := range s.Slots {
		if p.Max > 0 && counts[p.ID] > p.Max {
			return errors.New("proxy capacity exceeded")
		}
	}
	slices.Sort(ids)
	changes := map[string]string{}
	for _, id := range ids {
		best := ""
		for _, p := range s.Slots {
			if p.Enabled && (p.Max == 0 || counts[p.ID] < p.Max) && (best == "" || counts[p.ID] < counts[best]) {
				best = p.ID
			}
		}
		if best == "" {
			return errors.New("not enough enabled proxy capacity")
		}
		changes[id] = best
		if !g.accounts[id].Disabled {
			counts[best]++
		}
	}
	if err := g.commitSettingsLocked(s, ids, changes); err != nil {
		return err
	}
	// Limit changes do not invalidate catalogs or outstanding upstream calls.
	if !slices.Equal(s.Slots, g.cfg.Slots) || s.Config.Timeout != g.cfg.Config.Timeout {
		for _, client := range g.clients {
			client.CloseIdleConnections()
		}
		clear(g.clients)
		for _, a := range g.accounts {
			a.version++
			a.models = nil
			a.catalogErr = nil
		}
	}
	if s.Config.Stop && !g.cfg.Config.Stop {
		g.jobs.stop("", false)
		for t := range g.outbound {
			t.cancel()
		}
		for _, c := range g.clients {
			c.CloseIdleConnections()
		}
	}
	trimHistory := s.Config.historyDays() < g.cfg.Config.historyDays()
	g.cfg = s
	for key, usage := range g.modelUsage {
		if _, ok := s.Config.ModelLimits[key]; !ok && usage.inflight == 0 {
			delete(g.modelUsage, key)
		}
	}
	if trimHistory && len(g.checkinDays) > 0 {
		g.saveCheckinHistoryLocked(time.Now())
	}
	g.logMax.Store(int64(s.Config.LogMaxEntries))
	g.signalCapacityLocked()
	for id, slot := range changes {
		g.accounts[id].Slot = slot
	}
	return nil
}

func accountLimit(value any) (int, error) {
	var n int
	if value == nil || decode(encode(value), &n) != nil || n < 0 || n > 1000 {
		return 0, errors.New("max_concurrent must be an integer from 0 to 1000 (0 inherits default)")
	}
	return n, nil
}

func (g *gateway) change(action string, a *account, m obj) error {
	var evicted []*http.Client
	defer func() { closeIdleClients(evicted) }()
	if action == "recover" {
		g.budgetMu.Lock()
		defer g.budgetMu.Unlock()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.accounts[a.UID] != a {
		return errors.New("unknown account")
	}
	d := a.Account
	switch action {
	case "enable":
		d.Disabled = false
	case "disable":
		d.Disabled = true
	case "set-all":
		v, ok := m["enabled"].(bool)
		if !ok {
			return errors.New("enabled required")
		}
		d.Disabled = !v
	case "tasks":
		d.TasksOff = m["enabled"] != true
	case "note":
		d.Note = str(m["note"])
	case "group":
		d.Group = str(m["group"])
	case "recover":
		return g.recoverLocked(a, m)
	case "limits":
		defer g.signalCapacityLocked()
		for k, field := range map[string]*int{"rpm": &d.RPM, "daily_limit": &d.Daily, "max_concurrent": &d.Concurrent} {
			if v, ok := m[k]; ok {
				if v == nil || decode(encode(v), field) != nil || *field < 0 {
					return errors.New("limits must be non-negative integers")
				}
			}
		}
		if d.Concurrent > 1000 {
			return errors.New("invalid concurrency")
		}
		return g.saveLocked(a, d)
	case "max-concurrent":
		n, err := accountLimit(m["max_concurrent"])
		if err != nil {
			return err
		}
		d.Concurrent = n
		defer g.signalCapacityLocked()
		// Safe during an active stream. Only subsequent allocations use the new limit.
		return g.saveLocked(a, d)
	case "weight":
		if v := m["weight"]; v == nil || decode(encode(v), &d.Weight) != nil || d.Weight < 1 || d.Weight > 100 {
			return errors.New("weight must be an integer from 1 to 100")
		}
	case "proxy":
		d.Slot = str(m["slot_id"])
	case "user-agent":
		d.UA = str(m["user_agent"])
	case "reserve-credits":
		if v := m["reserve_credits"]; v == nil || decode(encode(v), &d.Reserve) != nil || d.Reserve < 0 {
			return errors.New("reserve_credits must be a non-negative number")
		}
	case "disabled-models":
		var blocked []string
		if decode(encode(m["disabled_models"]), &blocked) != nil || blocked == nil {
			return errors.New("disabled_models must be an array of model IDs")
		}
		for _, id := range blocked {
			if strings.TrimSpace(id) == "" {
				return errors.New("empty model ID")
			}
		}
		d.Block = blocked
	case "clear-model-cooldown":
		model, ok := m["model"].(string)
		if !ok {
			return errors.New("model must be a string")
		}
		if model == "" {
			clear(a.modelCooldowns)
		} else {
			delete(a.modelCooldowns, modelKey(model))
		}
		g.signalCapacityLocked()
		return nil
	case "clear-cooldown":
		now := time.Now().Unix()
		if d.Hold != "" || d.RateUntil > now {
			return errors.New("当前状态不能通过解除冷却恢复，请查看风险事件")
		}
		for _, until := range a.modelCooldowns {
			if until > now && d.Until <= now {
				return errors.New("请使用清除模型冷却操作")
			}
		}
		d.Until = 0
		d.Failures = 0
		d.Reason = ""
	case "delete", "delete-disabled":
		if action == "delete-disabled" && !a.Disabled {
			return errors.New("账号已启用，已跳过删除")
		}
		if g.cfg.Config.hasActivityUID(a.UID) {
			return errors.New("请先关闭该账号的活动自动检查")
		}
		if a.busy > 0 || a.active > 0 {
			return errors.New("account busy")
		}
		if e := os.Remove(g.path(a.UID)); e != nil {
			return errors.New("cannot delete account")
		}
		delete(g.accounts, a.UID)
		evicted = g.evictAccountClientsLocked(a.UID)
		g.revokeClaimTicketsLocked(a.UID)
		for _, kind := range []string{"catalog", "bills"} {
			_ = os.Remove(g.cachePath(a.UID, kind))
		}
		return nil
	default:
		return errors.New("unknown account operation")
	}
	// Metadata and disabling must remain available during long streams.
	// They change neither the route nor the identity of the catalog.
	switch action {
	case "proxy":
		slotChanged := d.Slot != a.Slot
		if err := g.putLocked(d); err != nil {
			return err
		}
		if slotChanged {
			evicted = g.evictAccountClientsLocked(a.UID)
		}
		return nil
	case "user-agent":
		return g.putLocked(d)
	case "set-all", "enable":
		if !d.Disabled && a.Disabled {
			if err := g.assignLocked(&d); err != nil {
				return err
			}
		}
	}
	slotChanged := d.Slot != a.Slot
	if err := g.saveLocked(a, d); err != nil {
		return err
	}
	if slotChanged {
		a.version++
		a.models = nil
		a.catalogErr = nil
		a.catalogFinished = time.Time{}
		a.fetched = time.Time{}
		evicted = g.evictAccountClientsLocked(a.UID)
	}
	if d.Disabled {
		g.revokeClaimTicketsLocked(a.UID)
	}
	if action == "enable" || action == "set-all" && !d.Disabled || action == "clear-cooldown" {
		g.signalCapacityLocked()
	}
	return nil
}
func (g *gateway) selected(m obj, allowAll bool) ([]*account, error) {
	all := g.all()
	id := str(m["uid"])
	ids := list(m["uids"])
	if _, ok := m["uids"]; ok && len(ids) == 0 {
		return nil, errors.New("uids must be a nonempty array")
	}
	if id != "" {
		ids = []any{id}
	}
	if len(ids) == 0 {
		if allowAll {
			return all, nil
		}
		return nil, errors.New("uid required")
	}
	out := []*account{}
	for _, id := range ids {
		i := slices.IndexFunc(all, func(a *account) bool { return a.UID == str(id) })
		if i < 0 {
			return nil, errors.New("unknown uid")
		}
		if !slices.Contains(out, all[i]) {
			out = append(out, all[i])
		}
	}
	return out, nil
}
func (g *gateway) runAdmin(ctx context.Context, path string, m obj) (obj, error) {
	switch path {
	case "accounts/claim-ticket":
		return g.claimTicketLinks(str(m["uid"]))
	case "accounts/claim-auto":
		return g.claimAutoAdmin(ctx, str(m["uid"]))
	case "accounts/bind-device":
		return g.bindDevice(ctx, str(m["uid"]))
	case "activity/check":
		return g.checkActivities(ctx, m)
	case "activity/resolve":
		return g.resolveDraw(m)
	case "jobs/start":
		return g.startJob(m)
	case "jobs/cancel":
		if id := str(m["id"]); id == "" || !g.jobs.stop(id, false) {
			return nil, errors.New("unknown job id")
		}
		return g.listJobs(), nil
	case "feihu/settings":
		if e := g.updateFeihuSettings(m); e != nil {
			return nil, e
		}
		return g.feihuPublicState(), nil
	case "feihu/test":
		if g.config().Stop {
			return nil, localFailure(503, "outbound_stopped", "所有出站请求已停止")
		}
		rs := g.feihuState()
		rs.mu.Lock()
		user, pass, _ := rs.credentialsLocked()
		if rs.configErr != nil {
			rs.mu.Unlock()
			return nil, errors.New("飞狐配置无效")
		}
		fc := rs.fc
		rs.mu.Unlock()
		if v := str(m["user"]); v != "" {
			user = v
		}
		if v := str(m["pass"]); v != "" {
			pass = v
		}
		// A connection test always validates the supplied identity independently.
		testClient := newFeihuClient()
		testClient.owner = g
		testClient.bases = fc.bases
		testClient.httpClient = fc.httpClient
		info, err := testClient.test(ctx, user, pass)
		if err != nil {
			return nil, err
		}
		out := obj{"ok": true}
		for k, v := range info {
			out[k] = v
		}
		return out, nil
	case "feihu/start":
		if err := g.startReplenish("手动触发", false); err != nil {
			return nil, err
		}
		return g.feihuPublicState(), nil
	case "feihu/stop":
		g.stopReplenish()
		return g.feihuPublicState(), nil
	case "feihu/logs/clear":
		g.clearFeihuLogs()
		return g.feihuPublicState(), nil
	case "usage/clear":
		if err := g.clearUsage(); err != nil {
			return nil, err
		}
		return obj{"ok": true}, nil
	case "audit/clear":
		if err := g.clearAudit(); err != nil {
			return nil, err
		}
		return obj{"ok": true}, nil
	case "settings":
		if e := g.settings(m); e != nil {
			return nil, e
		}
		return g.state(), nil
	case "accounts/qr/start", "accounts/qr/poll", "accounts/sms/send", "accounts/sms/login":
		return g.interactive(ctx, path, m)
	case "accounts/sms/page/start", "accounts/sms/page/poll":
		return g.smsPageAdmin(path, m)
	case "accounts/oauth/start", "accounts/oauth/poll", "accounts/oauth/callback", "accounts/oauth/cancel":
		return g.authorization(ctx, path, m)
	case "accounts/delete-disabled":
		return g.deleteDisabled()
	case "models/refresh":
		v, p := g.adminModels(ctx, obj{}, true)
		if p != nil {
			return nil, p
		}
		return obj{"ok": true, "data": v}, nil
	case "models/toggle":
		return g.toggleModel(m)
	case "proxies/test":
		g.mu.Lock()
		slot := str(m["slot_id"])
		c, e := g.clientLocked(slot)
		g.mu.Unlock()
		if e != nil {
			return nil, e
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		start := time.Now()
		resp, p := g.send(ctx, route{client: c, slot: slot, ua: agentName("health")}, g.origin+"/", "", nil, nil)
		if p != nil {
			return nil, p
		}
		resp.Body.Close()
		return obj{"ok": true, "status": resp.StatusCode, "elapsed_ms": time.Since(start).Milliseconds()}, nil
	}
	action := strings.TrimPrefix(path, "accounts/")
	if action == "recover" && (str(m["uid"]) == "" || m["uids"] != nil) {
		return nil, errors.New("请逐个确认账号恢复")
	}
	all := slices.Contains([]string{"keepalive", "test", "credits/refresh", "checkin", "set-all", "desktop-bonus"}, action)
	if !strings.HasPrefix(path, "accounts/") && !slices.Contains([]string{"keepalive", "test", "credits/refresh"}, path) {
		return nil, errors.New("unknown action")
	}
	selected, e := g.selected(m, all)
	if e != nil {
		return nil, e
	}
	return g.runSelected(ctx, action, m, selected)
}
func (g *gateway) deleteDisabled() (obj, error) {
	var targets []*account
	for _, a := range g.all() {
		g.mu.Lock()
		disabled := g.accounts[a.UID] == a && a.Disabled
		g.mu.Unlock()
		if disabled {
			targets = append(targets, a)
		}
	}
	rows := make([]obj, 0, len(targets))
	deleted, failed := 0, 0
	for _, a := range targets {
		row := obj{"uid": a.UID, "ok": true}
		if err := g.change("delete-disabled", a, nil); err != nil {
			row["ok"] = false
			row["error"] = err.Error()
			failed++
		} else {
			deleted++
		}
		rows = append(rows, row)
	}
	return obj{"ok": failed == 0, "deleted": deleted, "failed": failed, "results": rows}, nil
}
func batchStopProblem(p *problem) bool {
	if p == nil {
		return false
	}
	if p.Code == "outbound_stopped" || restricted(p.Code) {
		return true
	}
	if p.Status == 429 {
		if !p.Local {
			return true
		}
		switch p.Code {
		case "global_rpm", "global_hourly", "global_daily", "global_busy":
			return true
		}
	}
	return false
}
func (g *gateway) runSelected(ctx context.Context, action string, m obj, selected []*account) (obj, error) {
	rows := []obj{}
	success := true
	deleted, failed := 0, 0
	grantedCount := 0
	batchDelete := action == "delete" && len(selected) > 1
	for _, a := range selected {
		row := obj{"uid": a.UID, "ok": true}
		var p *problem
		switch action {
		case "test":
			var models map[string]obj
			models, p = g.catalog(ctx, a, true)
			row["models"] = len(models)
		case "keepalive":
			p = g.token(ctx, a, "")
		case "probe-recover":
			p = g.probeRecoverAccount(ctx, a)
		case "credits", "credits/refresh":
			row["data"], p = g.balanceForce(ctx, a, true)
			if p == nil && action == "credits" {
				p = g.recentBills(ctx, a, row)
			}
		case "checkin":
			row["data"], p = g.checkin(ctx, a)
		case "desktop-bonus":
			var granted bool
			var st string
			granted, st, p = g.claimDesktopLoginBonus(ctx, a)
			row["granted"] = granted
			row["data"] = obj{"granted": granted, "status": st}
			if granted {
				grantedCount++
			}
		default:
			if err := g.change(action, a, m); err != nil {
				if batchDelete {
					row["ok"] = false
					row["error"] = err.Error()
					success = false
					failed++
					rows = append(rows, row)
					continue
				}
				return nil, err
			}
			if action == "delete" {
				deleted++
			}
		}
		if data := object(row["data"]); data != nil {
			g.mu.Lock()
			row["data"] = cloneAdminData(data)
			g.mu.Unlock()
		}
		if p != nil {
			g.penalize(a, p)
			row["ok"] = false
			row["error"] = p.Code
			if p.Wait > 0 {
				row["retry_after"] = p.Wait
			}
			if batchStopProblem(p) || len(selected) == 1 && (p.Status == 429 || p.Code == "review_required") {
				rows = append(rows, row)
				for _, rest := range selected[len(rows):] {
					rows = append(rows, obj{"uid": rest.UID, "ok": false, "skipped": true})
				}
				return obj{"ok": false, "results": rows}, p
			}
			success = false
		}
		rows = append(rows, row)
	}
	out := obj{"ok": success, "results": rows}
	if action == "delete" {
		out["deleted"] = deleted
		out["failed"] = failed
	}
	if action == "desktop-bonus" {
		out["granted_count"] = grantedCount
	}
	if len(rows) == 1 {
		maps.Copy(out, rows[0])
	}
	return out, nil
}
func (g *gateway) admin(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/admin/")
	if r.Method == "GET" {
		switch path {
		case "state", "accounts", "proxies", "settings":
			writeJSON(w, 200, g.state())
		case "audit", "risks":
			writeJSON(w, 200, g.auditRows(path == "risks", r.URL.Query().Get("limit")))
		case "feihu":
			writeJSON(w, 200, g.feihuPublicState())
		case "activity":
			writeJSON(w, 200, g.activityView())
		case "checkin/history":
			writeJSON(w, 200, g.checkinHistory())
		case "jobs":
			writeJSON(w, 200, g.listJobs())
		case "usage":
			v := g.usage(r.URL.Query().Get("limit"))
			v["rows"] = cloneAdminData(v["rows"])
			redactPublicSecrets(v)
			writeJSON(w, 200, v)
		case "models":
			view := obj{}
			models, p := g.adminModels(r.Context(), view, false)
			if p != nil {
				writeProblemData(w, p, false, obj{"catalogs": view})
				return
			}
			writeJSON(w, 200, obj{"ok": true, "data": models, "catalogs": view})
		default:
			http.NotFound(w, r)
		}
		return
	}
	if r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	if (path == "accounts/claim-ticket" || path == "accounts/claim-auto" || path == "accounts/desktop-bonus") && r.Header.Get("X-Raccoon-Admin") != "1" {
		writeProblem(w, fail(403, "admin_header_required", "X-Raccoon-Admin: 1 required"), false)
		return
	}
	if path == "accounts/export" {
		g.exportAccounts(w, r)
		return
	}
	if path == "accounts/import" {
		b, p := readBody(w, r, 32<<20)
		if p != nil {
			writeProblem(w, p, false)
			return
		}
		var data any
		if decode(bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), &data) != nil {
			writeProblem(w, fail(400, "invalid_json", "invalid JSON"), false)
			return
		}
		m := object(data)
		if m == nil {
			m = obj{"credentials": data}
		}
		v, err := g.imports(r.Context(), m, r.URL.Query().Get("mode"), r.URL.Query().Get("preview") == "1")
		if err != nil {
			if prob, ok := err.(*problem); ok {
				writeProblem(w, prob, false)
				return
			}
			writeProblem(w, fail(400, "import", err.Error()), false)
			return
		}
		writeJSON(w, 200, v)
		return
	}
	m, p := readObj(w, r, 4<<20)
	if p != nil {
		writeProblem(w, p, false)
		return
	}
	v, e := g.runAdmin(r.Context(), path, m)
	if e != nil {
		if prob, ok := e.(*problem); ok {
			redactPublicSecrets(v)
			writeProblemData(w, prob, false, v)
		} else {
			writeProblem(w, fail(400, "admin", e.Error()), false)
		}
		return
	}
	redactPublicSecrets(v)
	writeJSON(w, 200, v)
}
