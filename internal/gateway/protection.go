package gateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

func agentName(_ string) string {
	return randomElectronUA()
}

type counter struct {
	Sequence   uint64  `json:"sequence,omitempty"`
	Day        string  `json:"day"`
	Today      int     `json:"today"`
	Refresh    int     `json:"refreshes"`
	Recent     []int64 `json:"recent_ms"`
	RecentHour []int64 `json:"recent_hour_ms,omitempty"`
	Review     string  `json:"review,omitempty"`
	Since      int64   `json:"since,omitempty"`
}

func (g *gateway) loadLimits() error {
	b, err := os.ReadFile(filepath.Join(g.dir, "limits.json"))
	if os.IsNotExist(err) {
		if _, e := os.Stat(filepath.Join(g.dir, "limits.wal")); !os.IsNotExist(e) {
			return errors.New("missing limits.json for journal")
		}
		return nil
	}
	if err != nil {
		return err
	}
	if decode(b, &g.limits) != nil || g.limits == nil {
		return errors.New("invalid limits.json")
	}
	for _, c := range g.limits {
		if c == nil || c.Today < 0 || !slices.IsSorted(c.Recent) || !slices.IsSorted(c.RecentHour) {
			return errors.New("invalid limit counter")
		}
	}
	return g.replayBudget()
}
func (g *gateway) persistLimitsLocked() bool {
	g.budgetError = atomicSave(filepath.Join(g.dir, "limits.json"), g.limits) != nil
	return !g.budgetError
}

// The empty UID owns the gateway-wide counter, including pre-login calls.
func (g *gateway) countLocked(id string, now time.Time) *counter {
	c := g.limits[id]
	if c == nil {
		c = &counter{}
		g.limits[id] = c
	}
	day := now.In(beijing).Format(time.DateOnly)
	if day > c.Day {
		c.Day = day
		c.Today = 0
		c.Refresh = 0
	}
	for len(c.Recent) > 0 && c.Recent[0] <= now.UnixMilli()-60000 {
		c.Recent = c.Recent[1:]
	}
	for len(c.RecentHour) > 0 && c.RecentHour[0] <= now.UnixMilli()-3600000 {
		c.RecentHour = c.RecentHour[1:]
	}
	return c
}
func (c *counter) charge(now time.Time, kind string) {
	c.Today++
	if kind == "refresh" {
		c.Refresh++
	}
	ms := now.UnixMilli()
	if n := len(c.Recent); n > 0 {
		ms = max(ms, c.Recent[n-1])
	}
	if n := len(c.RecentHour); n > 0 {
		ms = max(ms, c.RecentHour[n-1])
	}
	c.Recent = append(c.Recent, ms)
	c.RecentHour = append(c.RecentHour, ms)
}
func (c *counter) view() obj {
	return obj{"day": c.Day, "today": c.Today, "minute": len(c.Recent), "hour": len(c.RecentHour), "refreshes": c.Refresh}
}
func rateError(code string, wait int64) *problem {
	p := fail(429, code, "request limit reached")
	p.Wait = max(1, wait)
	p.Local = true
	return p
}
func (c *counter) check(now time.Time, rpm, day int, scope string) *problem {
	var p *problem
	if rpm > 0 && len(c.Recent) >= rpm {
		ms := c.Recent[len(c.Recent)-rpm] + 60000 - now.UnixMilli()
		p = rateError(scope+"_rpm", (ms+999)/1000)
	}
	if day > 0 && c.Today >= day {
		t := now.In(beijing)
		wait := time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, beijing).Unix() - t.Unix()
		if p == nil || p.Wait < wait {
			p = rateError(scope+"_daily", wait)
		}
	}
	return p
}
func (c *counter) checkHour(now time.Time, hourLimit int, scope string) *problem {
	if hourLimit <= 0 || len(c.RecentHour) < hourLimit {
		return nil
	}
	ms := c.RecentHour[len(c.RecentHour)-hourLimit] + 3600000 - now.UnixMilli()
	return rateError(scope+"_hourly", (ms+999)/1000)
}
func (a *account) rates(cfg Config) (int, int) {
	rpm, day := a.RPM, a.Daily
	if rpm == 0 {
		rpm = cfg.RPM
	}
	if day == 0 {
		day = cfg.Daily
	}
	return rpm, day
}
func (g *gateway) quotaLocked(a *account, now time.Time) *problem {
	cfg := g.cfg.Config
	gc := g.countLocked("", now)
	p := gc.check(now, cfg.GlobalRPM, cfg.GlobalDaily, "global")
	if h := gc.checkHour(now, cfg.GlobalHourly, "global"); h != nil && (p == nil || h.Wait > p.Wait) {
		p = h
	}
	if a != nil {
		rpm, day := a.rates(cfg)
		q := g.countLocked(a.UID, now).check(now, rpm, day, "account")
		if p == nil || q != nil && q.Wait > p.Wait {
			return q
		}
	}
	return p
}
func (a *account) blocked(now int64, creditCheck bool) *problem {
	switch {
	case a.Hold == "review":
		return localFailure(403, "review_required", "账号已暂停，需管理员确认恢复")
	case a.storageError:
		return localFailure(503, "account_storage", "账号保存失败，已暂停")
	case a.Disabled:
		return localFailure(503, "disabled", "账号已停用")
	case a.recovery != nil:
		return localFailure(409, "recovering", "账号正在探测恢复")
	case a.Hold == "login":
		return localFailure(403, "login_required", "账号需要重新授权")
	case a.Hold == "credits" && !creditCheck:
		return localFailure(402, "credits", "请先确认余额已恢复")
	}
	return a.cooldownBlock(now)
}

func (a *account) cooldownBlock(now int64) *problem {
	if a.RateUntil > now {
		return rateError("upstream_limit", a.RateUntil-now)
	}
	if a.Until > now {
		return localFailure(503, "cooldown", "账号冷却中")
	}
	return nil
}
func localFailure(status int, code, msg string) *problem {
	p := fail(status, code, msg)
	p.Local = true
	return p
}

type backgroundKey struct{}
type creditCheckKey struct{}
type permit struct {
	model       string
	clientModel string

	requestID  string
	g          *gateway
	a          *account
	kind       string
	cancel     context.CancelFunc
	start      time.Time
	background bool
	control    bool
	version    uint64
	once       sync.Once
}

func category(path string) string {
	switch {
	case strings.HasSuffix(path, "/lottery/draw"):
		return "draw"
	case strings.Contains(path, "/community/v1/activities/"):
		return "activity"
	case strings.HasSuffix(path, "/refresh"):
		return "refresh"
	case strings.HasSuffix(path, "/model_catalog"):
		return "catalog"
	case strings.Contains(path, "/images/"):
		return "image"
	case strings.HasSuffix(path, "/messages"), strings.HasSuffix(path, "/chat/completions"):
		return "inference"
	case strings.Contains(path, "/points/"), strings.HasSuffix(path, "/setting_info"):
		return "points"
	case strings.HasSuffix(path, "/"):
		return "proxy"
	}
	return "auth"
}

// Control work can borrow one extra slot per account, bounded globally.
func (a *account) atCapacity(cfg Config, control bool) bool {
	extra := 0
	if cfg.ControlReserve > 0 && (control || a.controls > 0) {
		extra = 1
	}
	return a.active >= a.concurrencyLimit(cfg)+extra
}

func (g *gateway) signalCapacityLocked() {
	if g.capacityChanged != nil {
		close(g.capacityChanged)
		g.capacityChanged = nil
	}
}

// Caller owns g.mu and budgetMu. The permit cannot leave the queue before
// the entire batch has reached durable storage.
func (g *gateway) reserveLocked(ctx context.Context, rt route, kind string, prev map[string]counter) (context.Context, *permit, *problem) {
	cfg := g.cfg.Config
	if cfg.Stop {
		return ctx, nil, localFailure(503, "outbound_stopped", "所有出站请求已停止")
	}
	if ctx.Err() != nil {
		return ctx, nil, netProblem(ctx.Err())
	}
	now := time.Now()
	a := rt.owner
	control := controlRequest(rt, kind)
	bg := ctx.Value(backgroundKey{}) == true
	if bg && !cfg.Enabled {
		return ctx, nil, localFailure(503, "paused", "后台任务暂停")
	}
	if a != nil {
		if kind == "activity" && !cfg.hasActivityUID(a.UID) {
			return ctx, nil, localFailure(409, "activity_changed", "活动配置已变更")
		}
		if kind == "draw" {
			order, ok := ctx.Value(drawKey{}).(drawRecord)
			if !ok || order.UID != a.UID || !order.allowed(cfg) {
				return ctx, nil, localFailure(409, "activity_changed", "活动配置或日期已变更")
			}
		}
		if g.accounts[a.UID] != a || a.version != rt.version || (!rt.reauth && a.Access != rt.access) || bg && a.TasksOff {
			return ctx, nil, localFailure(409, "changed", "账号已变更")
		}
		if p := rt.accountBlockLocked(ctx, cfg, now, kind); p != nil {
			return ctx, nil, p
		}
		if a.atCapacity(cfg, control) {
			return ctx, nil, rateError("account_busy", 1)
		}
	}
	extra := cfg.ControlReserve
	if !control {
		extra = min(extra, g.controls)
	}
	if g.active >= cfg.GlobalConcurrent+extra {
		return ctx, nil, rateError("global_busy", 1)
	}
	if p := g.quotaLocked(a, now); p != nil {
		return ctx, nil, p
	}
	global := g.countLocked("", now)
	if _, ok := prev[""]; !ok {
		prev[""] = *global
	}
	global.charge(now, kind)
	global.Sequence++
	if a != nil {
		c := g.countLocked(a.UID, now)
		if _, ok := prev[a.UID]; !ok {
			prev[a.UID] = *c
		}
		c.charge(now, kind)
	}
	child, cancel := context.WithCancel(ctx)
	ticket := &permit{g: g, a: a, kind: kind, model: rt.model, cancel: cancel, start: now, background: bg, control: control, version: rt.version}
	if rt.inference != nil {
		ticket.clientModel = rt.inference.clientModel
	}
	if tr, ok := ctx.Value(traceKey{}).(*requestTrace); ok {
		ticket.requestID = tr.id
	}
	g.outbound[ticket] = struct{}{}
	g.active++
	if control {
		g.controls++
		if a != nil {
			a.controls++
		}
	}
	if a != nil {
		a.active++
	}
	return child, ticket, nil
}
func (t *permit) dropLocked() {
	t.cancel()
	delete(t.g.outbound, t)
	t.g.active--
	t.g.signalCapacityLocked()
	if t.control {
		t.g.controls--
		if t.a != nil {
			t.a.controls--
		}
	}
	if t.a != nil {
		t.a.active--
	}
}
func (t *permit) finish(status int) {
	t.once.Do(func() {
		g := t.g
		g.mu.Lock()
		t.dropLocked()
		g.mu.Unlock()
		uid := ""
		if t.a != nil {
			uid = t.a.UID
		}
		g.audit(obj{"event": "request", "request_id": t.requestID, "account": uid, "kind": t.kind, "background": t.background, "status": status, "elapsed_ms": time.Since(t.start).Milliseconds()})
	})
}

type accountedBody struct {
	io.ReadCloser
	ticket *permit
	status int
}

func (t *permit) observe(p *problem) {
	if p == nil || p.Handled {
		return
	}
	if p.Status == 401 {
		p.authVersion = t.version
	}
	// Scope this exception to the actual response, not to the caller of
	// catalog: a token refresh or IAM confirmation can also return 200114.
	if t.a != nil && t.kind == "catalog" && p.Code == "200114" {
		if wait := t.g.config().ModelDeniedCooldown; wait > 0 {
			t.g.audit(obj{"event": "limited", "request_id": t.requestID, "kind": t.kind, "account": t.a.UID, "status": p.Status, "code": p.Code, "background": t.background, "retry_after": wait})
			p.Code, p.Message = "catalog_denied", "上游拒绝访问模型目录（200114），请稍后重试"
			p.Handled, p.Wait = true, int64(wait)
			return
		}
	}
	if t.a != nil && (restricted(p.Code) || p.Status == 429 || p.Status == 402) {
		p.clientModel = t.clientModel
		t.g.penalizeModel(t.a, t.model, p)
	} else if t.a == nil || p.Status == 401 {
		id := ""
		if t.a != nil {
			id = t.a.UID
		}
		t.g.audit(obj{"event": "error", "request_id": t.requestID, "kind": t.kind, "account": id, "status": p.Status, "code": p.Code, "background": t.background})
	}
}

func (b *accountedBody) Close() error {
	defer b.ticket.finish(b.status)
	return b.ReadCloser.Close()
}

func (g *gateway) compactAuditLocked(maxEntries int) {
	path := filepath.Join(g.dir, "audit.jsonl")
	kept := make([][]byte, 0, min(maxEntries, max(g.auditDiskLines, 64)))
	for _, name := range []string{path + ".1", path} {
		f, err := os.Open(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			g.auditError = true
			return
		}
		s := bufio.NewScanner(f)
		s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for s.Scan() {
			line := append([]byte(nil), s.Bytes()...)
			kept = append(kept, line)
			if len(kept) > maxEntries {
				kept = kept[len(kept)-maxEntries:]
			}
		}
		f.Close()
		if s.Err() != nil {
			g.auditError = true
			return
		}
	}
	if err := writeJSONLinesAtomic(path, kept); err != nil {
		g.auditError = true
		return
	}
	_ = os.Remove(path + ".1")
	g.auditDiskLines = len(kept)
	if len(g.risks) > maxEntries {
		drop := len(g.risks) - maxEntries
		clear(g.risks[:drop])
		g.risks = append([]obj(nil), g.risks[drop:]...)
	}
	g.currentRisks = len(g.risks)
}

func (g *gateway) audit(m obj) {
	m["ts"] = time.Now().Unix()
	maxEntries := g.logMaxEntries()
	g.auditMu.Lock()
	defer g.auditMu.Unlock()
	path := filepath.Join(g.dir, "audit.jsonl")
	if info, e := os.Stat(path); e == nil && info.Size() >= 32<<20 {
		if os.Rename(path, path+".1") != nil {
			g.auditError = true
			return
		}
		drop := max(0, len(g.risks)-g.currentRisks)
		clear(g.risks[:drop])
		g.risks = g.risks[drop:]
		g.currentRisks = 0
		g.auditDiskLines = 0
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if e == nil {
		_, e = f.Write(append(encode(m), '\n'))
		if err := f.Close(); e == nil {
			e = err
		}
	}
	g.auditError = e != nil
	if e == nil {
		g.auditDiskLines++
		if m["event"] != "request" {
			g.rememberRiskLocked(m, maxEntries)
		}
		if g.auditDiskLines > maxEntries+max(100, maxEntries/5) {
			g.compactAuditLocked(maxEntries)
		}
	}
}

func (g *gateway) clearAudit() error {
	g.auditMu.Lock()
	defer g.auditMu.Unlock()
	g.risks = nil
	g.currentRisks = 0
	g.auditDiskLines = 0
	g.auditError = false
	path := filepath.Join(g.dir, "audit.jsonl")
	for _, name := range []string{path, path + ".1"} {
		if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (g *gateway) trimAuditToLimit() {
	maxEntries := g.logMaxEntries()
	g.auditMu.Lock()
	defer g.auditMu.Unlock()
	_, rotatedErr := os.Stat(filepath.Join(g.dir, "audit.jsonl.1"))
	if len(g.risks) > maxEntries || g.auditDiskLines > maxEntries || !os.IsNotExist(rotatedErr) {
		g.compactAuditLocked(maxEntries)
	}
}

// Rebuild the bounded event tail once, before accepting traffic. Risk views
// never need to scan the request log while blocking audit writers.
func (g *gateway) loadRiskHistory() {
	maxEntries := g.logMaxEntries()
	path := filepath.Join(g.dir, "audit.jsonl")
	for _, name := range []string{path + ".1", path} {
		g.currentRisks = 0
		f, err := os.Open(name)
		if err != nil {
			continue
		}
		s := bufio.NewScanner(f)
		s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for s.Scan() {
			g.auditDiskLines++
			if bytes.Contains(s.Bytes(), []byte("\"event\":\"request\"")) {
				continue
			}
			var m obj
			if decode(s.Bytes(), &m) == nil && m != nil && m["event"] != "request" {
				g.rememberRiskLocked(m, maxEntries)
			}
		}
		if s.Err() != nil {
			g.auditError = true
		}
		f.Close()
	}
}
func (g *gateway) rememberRiskLocked(m obj, maxEntries int) {
	g.currentRisks++
	g.risks = append(g.risks, m)
	if len(g.risks) > maxEntries {
		drop := len(g.risks) - maxEntries
		clear(g.risks[:drop])
		g.risks = g.risks[drop:]
	}
}
func (g *gateway) auditRows(onlyEvents bool, limit string) obj {
	maxEntries := g.logMaxEntries()
	n, _ := strconv.Atoi(limit)
	if n < 1 {
		n = 200
	}
	n = min(n, maxEntries)
	g.auditMu.RLock()
	defer g.auditMu.RUnlock()
	failed := g.auditError
	if onlyEvents {
		rows := append([]obj{}, g.risks[max(0, len(g.risks)-n):]...)
		slices.Reverse(rows)
		return obj{"ok": true, "rows": rows, "audit_error": failed, "max_entries": maxEntries}
	}
	rows := []obj{}
	path := filepath.Join(g.dir, "audit.jsonl")
	for _, name := range []string{path + ".1", path} {
		f, e := os.Open(name)
		if e != nil {
			continue
		}
		s := bufio.NewScanner(f)
		s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		if info, err := f.Stat(); err == nil && info.Size() > int64(n+1)*1024 {
			_, _ = f.Seek(-int64(n+1)*1024, io.SeekEnd)
			s.Scan()
		}
		for s.Scan() {
			var m obj
			if decode(s.Bytes(), &m) == nil {
				rows = append(rows, m)
				if len(rows) > n {
					rows = rows[1:]
				}
			}
		}
		f.Close()
	}
	slices.Reverse(rows)
	return obj{"ok": true, "rows": rows, "audit_error": failed, "max_entries": maxEntries}
}
