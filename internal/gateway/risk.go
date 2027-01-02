package gateway

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

func restricted(code string) bool {
	return code == "200108" || code == "200109" || code == "200114" || code == "policy_block"
}
func classifyText(status int, text string) *problem {
	if status == 403 && strings.TrimSpace(text) == "" {
		return fail(503, "edge_denied", "上游边缘节点拦截了当前出口请求，请稍后重试")
	}
	if restricted(strings.TrimSpace(text)) {
		return fail(403, strings.TrimSpace(text), "上游明确限制账号使用，需人工确认")
	}
	return classify(status, obj{"message": text})
}

var (
	serviceErrorCodes   = []string{"200901", "200902", "200903", "200904", "200905"}
	contextLimitPhrases = []string{
		"exceeds the context limit", "range of input length", "windowexceedederror",
		"maximum context length", "context length exceeded", "context length exceeds",
		"reduce the length of the messages", "exceeds the context window", "context window exceeded",
		"prompt is too long", "input is too long", "context_length_exceeded",
		"超出上下文", "上下文长度超", "上下文超限", "上下文窗口超", "输入过长",
	}
	contentFilterCodes = []string{"common_sensitive_words", "sensitive_words_error", "new_sensitive", "100041", "content_blocked"}
	rejectionPhrases   = []string{
		"content blocked", "content moderation", "moderation", "sensitive content",
		"unsafe content", "prohibited content", "policy violation", "violates policy",
		"safety policy", "not allowed to generate", "内容审核", "审核未通过",
		"内容违规", "违规内容", "敏感内容", "涉及敏感", "81011",
	}
)

func contextLimitSignal(text string) bool {
	lower := strings.ToLower(text)
	for _, s := range contextLimitPhrases {
		if strings.Contains(lower, s) {
			return true
		}
	}
	return false
}

func contentFilterSignal(codes []string, text string) bool {
	lower := strings.ToLower(text)
	for _, s := range contentFilterCodes {
		if strings.Contains(lower, s) || slices.Contains(codes, s) {
			return true
		}
	}
	if slices.Contains(codes, "1026") || strings.Contains(lower, "1026") {
		for _, w := range []string{"sensitive", "audit", "审核", "敏感", "内容"} {
			if strings.Contains(lower, w) {
				return true
			}
		}
	}
	return false
}

func rejectionPhraseSignal(text string) bool {
	lower := strings.ToLower(text)
	for _, s := range rejectionPhrases {
		if strings.Contains(lower, s) {
			return true
		}
	}
	return false
}

func quotaSignal(codes []string, msg string) bool {
	for _, c := range codes {
		if c == "1000007" || c == "14018" {
			return true
		}
	}
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "point_exhausted") || strings.Contains(lower, "credits exhausted") ||
		strings.Contains(msg, "[1000007]") || strings.Contains(msg, "[14018]") {
		return true
	}
	if strings.Contains(lower, "insufficient") {
		for _, w := range []string{"point", "credit", "balance", "quota", "余额", "积分", "额度"} {
			if strings.Contains(lower, w) {
				return true
			}
		}
	}
	for _, pair := range [][2]string{{"积分", "不足"}, {"积分", "耗尽"}, {"额度", "不足"}, {"额度", "耗尽"}, {"余额", "不足"}, {"余额", "耗尽"}} {
		if strings.Contains(lower, pair[0]) && strings.Contains(lower, pair[1]) {
			return true
		}
	}
	return strings.Contains(lower, "quota exceeded") || strings.Contains(lower, "quota exhausted")
}

// safeUpstreamParamMessage extracts a concise, non-sensitive validation reason
// from an upstream HTTP 400 invalid_request_error response. Upstream validation
// strings (e.g. "Request format error...", "unsupported image url: ...") tell the
// caller exactly what to fix; tracking suffixes like "(request_id: chatcmpl-...)"
// are stripped to keep messages compact.
func safeUpstreamParamMessage(m obj) string {
	e := object(m["error"])
	if e == nil {
		return ""
	}
	typ := str(e["type"])
	code := str(e["code"])
	msg := strings.TrimSpace(str(e["message"]))
	if msg == "" || typ != "invalid_request_error" {
		return ""
	}
	// Never forward account/auth codes disguised in validation envelopes.
	if restrictedMessage(msg) || restricted(code) || restrictedMessage(code) {
		return ""
	}
	// Strip trailing "(request_id: ...)" or "Request id: ..." noise while
	// keeping the human-readable cause (e.g. before "Request id:" too).
	for _, marker := range []string{"(request_id:", "Request id:", "request_id:"} {
		if idx := strings.Index(msg, marker); idx > 0 {
			msg = strings.TrimSpace(msg[:idx])
		}
	}
	msg = strings.Join(strings.Fields(msg), " ")
	const maxLen = 240
	if len(msg) > maxLen {
		msg = strings.ToValidUTF8(msg[:maxLen], "") + "..."
	}
	return msg
}

func classify(status int, m obj) *problem {
	e := object(m["error"])
	d := object(m["data"])
	// Never scan generated model content for error strings.
	if status >= 200 && status < 300 && m["error"] == nil && (str(m["code"]) == "" || str(m["code"]) == "0") && m["type"] != "error" {
		if m["choices"] != nil || m["content"] != nil || m["data"] != nil || m["message"] == nil {
			return nil
		}
		if _, ok := m["message"].(string); !ok {
			return nil
		}
		if !restrictedMessage(str(m["message"])) {
			return nil
		}
	}
	// Wrappers may carry a generic code alongside a more specific error_code.
	codes := []string{}
	for _, part := range []obj{e, d, m} {
		for _, key := range []string{"code", "error_code"} {
			if c := str(part[key]); c != "" && c != "0" {
				codes = append(codes, c)
			}
		}
	}
	msg := first(e, "message", "msg", "details", "detail", "error_description")
	if msg == "" {
		msg = first(m, "message", "msg", "details", "detail", "error_description")
	}
	if msg == "" {
		msg = first(d, "message", "msg")
	}
	if v, ok := m["error"].(string); ok {
		msg = v
	}
	hasCode := func(vals ...string) bool {
		for _, v := range vals {
			if slices.Contains(codes, v) || strings.Contains(msg, "["+v+"]") {
				return true
			}
		}
		return false
	}
	for _, v := range []string{"200108", "200109", "policy_block", "200114"} {
		if hasCode(v) || strings.TrimSpace(msg) == v {
			if v == "200114" && explicitAccountBlock(e, d, m) {
				return fail(403, "policy_block", "上游明确限制账号使用，需人工确认")
			}
			return fail(403, v, "上游限制了账号或模型服务，已暂停并等待人工确认")
		}
	}
	if restrictedMessage(msg) {
		return fail(403, "policy_block", "上游明确限制账号使用，需人工确认")
	}
	// Explicit refusals must not be replayed as generic service faults. Only
	// business codes (not type labels) qualify as billing rejections below.
	signals := append(codes, str(e["type"]), str(d["type"]), str(m["type"]))
	if contentFilterSignal(signals, msg) || slices.Contains(signals, "81011") || (status == 403 && rejectionPhraseSignal(msg) && !sessionDeadText(msg)) {
		return fail(400, "content_blocked", "上游内容审核拒答（账号未受影响）")
	}
	if slices.Contains(signals, "context_length_exceeded") || contextLimitSignal(msg) {
		return fail(400, "context_length_exceeded", "请求输入超过模型的上下文上限，请缩短输入或减少对话历史后重试")
	}
	if hasCode("200035") {
		return fail(400, "200035", "授权码已失效，请重新发起登录")
	}
	if hasCode("200103", "200113") || slices.Contains(signals, "rate_limit") ||
		slices.Contains(signals, "rate_limit_error") || slices.Contains(signals, "limiter_request_error") ||
		strings.Contains(strings.ToLower(msg), "request exceed max time") {
		return fail(429, "rate_limit", "upstream rate limit")
	}
	// Quota exhaustion wins over 5xx and generic 429 envelopes, while HTTP 401
	// keeps its refresh flow unless an explicit service code is present.
	if status != 401 && (status == 402 || quotaSignal(codes, msg)) {
		qc := "credits"
		for _, c := range codes {
			if c == "1000007" || c == "14018" {
				qc = c
				break
			}
		}
		return fail(402, qc, "insufficient credits")
	}
	// Service codes stay distinct from auth errors even in generic envelopes,
	// after explicit rate limit, content, and quota signals have been checked.
	for _, v := range serviceErrorCodes {
		if hasCode(v) {
			return fail(502, v, "upstream service unavailable")
		}
	}
	for _, authCode := range permanentAuthCodes {
		if hasCode(authCode) {
			return fail(401, authCode, "upstream authorization failed")
		}
	}
	// HTTP 401 must stay 401 so single-token refresh/reauth logic can react.
	if status == 401 {
		return fail(401, "auth", "upstream authorization failed")
	}
	switch {
	case status == 429:
		return fail(429, "rate_limit", "upstream rate limit")
	case status == 403:
		return fail(403, "permission_denied", "upstream permission denied")
	}
	if status < 400 || status > 599 {
		status = 502
	}
	if status == 400 {
		if detail := safeUpstreamParamMessage(m); detail != "" {
			return fail(400, "upstream_error", "upstream request failed: "+detail)
		}
	}
	// Unknown upstream values can contain reflected prompts or credentials.
	return fail(status, "upstream_error", "upstream request failed")
}

func sessionDeadText(msg string) bool {
	lower := strings.ToLower(msg)
	for _, s := range []string{"invalid token", "token expired", "登录态已失效", "凭证已失效", "请重新登录", "session expired"} {
		if strings.Contains(lower, s) {
			return true
		}
	}
	return false
}

// A generic inner message must not hide an account block in another
// error envelope when scoping a 200114 to a single model or catalog.
func explicitAccountBlock(parts ...obj) bool {
	for _, part := range parts {
		for _, key := range []string{"type", "message", "msg", "details", "detail", "error_description", "error"} {
			text, ok := part[key].(string)
			if !ok || negatedRestriction(text) {
				continue
			}
			if accountSuspended(text) {
				return true
			}
			for _, code := range []string{"200108", "200109", "policy_block"} {
				if strings.TrimSpace(text) == code || strings.Contains(text, "["+code+"]") {
					return true
				}
			}
		}
	}
	return false
}

func restrictedMessage(msg string) bool {
	if negatedRestriction(msg) {
		return false
	}
	return restricted(strings.TrimSpace(msg)) || strings.Contains(msg, "无权访问模型服务") ||
		strings.Contains(msg, "[200109]") || strings.Contains(msg, "[200108]") || strings.Contains(msg, "[200114]") || accountSuspended(msg)
}

func negatedRestriction(msg string) bool {
	return strings.Contains(msg, "未检测到") || strings.Contains(msg, "未被限制") || strings.Contains(msg, "没有检测到") || strings.Contains(msg, "不存在异常")
}

func accountSuspended(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(msg, "异常调用行为") && strings.Contains(msg, "限制使用") ||
		strings.Contains(msg, "账号已被临时限制") || strings.Contains(msg, "账号已被封禁") ||
		strings.Contains(lower, "account has been suspended") || strings.Contains(lower, "account is temporarily restricted")
}

const maxRetryAfterSeconds = 86400

func applyRetryAfter(resp *http.Response, p *problem) {
	if p == nil || p.Status != 429 {
		return
	}
	s := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if n, e := strconv.ParseInt(s, 10, 64); n >= 0 && (e == nil || errors.Is(e, strconv.ErrRange)) {
		p.Wait = min(n, maxRetryAfterSeconds)
	} else if t, e := http.ParseTime(s); e == nil {
		p.Wait = min(maxRetryAfterSeconds, max(1, t.Unix()-time.Now().Unix()))
	}
}
func (g *gateway) penalize(a *account, p *problem) {
	g.penalizeModel(a, "", p)
}

func (g *gateway) penalizeModel(a *account, model string, p *problem) {
	if p == nil || p.Handled || p.Local || p.Status == 499 || p.Code == "changed" ||
		p.Code == "context_length_exceeded" || p.Code == "content_blocked" || p.Code == "edge_denied" {
		return
	}
	p.Handled = true
	event := ""
	defer func() {
		if event != "" {
			g.audit(obj{"event": event, "account": a.UID, "status": p.Status, "code": p.Code, "retry_after": p.Wait})
		}
	}()
	if restricted(p.Code) {
		g.budgetMu.Lock()
		defer g.budgetMu.Unlock()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.accounts[a.UID] != a || p.Status == 401 && p.authVersion != 0 && p.authVersion != a.version {
		return
	}
	c := g.cfg.Config
	d := a.Account
	now := time.Now()
	event = "error"
	if d.Hold == "review" {
		return
	}
	key := modelKey(model)
	if key != "" && p.Code == "200114" && c.ModelDeniedCooldown > 0 {
		p.Wait = int64(c.ModelDeniedCooldown)
		p.Message = "上游拒绝了该模型服务，模型暂时冷却"
		a.coolModelLocked(key, now, p.Wait)
		event = "limited"
		return
	}
	if key != "" && p.Status == 429 && !restricted(p.Code) {
		a.rateLimitModelLocked(c, key, now, p)
		event = "limited"
		if a.rateErrCount == 1 {
			return
		}
	}
	d.Failures++
	factor := 1 << min(d.Failures-1, 8)
	switch {
	case restricted(p.Code):
		d.Hold = "review"
		lock := g.countLocked(a.UID, now)
		lock.Review, lock.Since = p.Code, now.Unix()
		g.persistLimitsLocked()
		event = "review"
		for t := range g.outbound {
			if t.a == a {
				t.cancel()
			}
		}
		if c.Webhook != "" && now.Sub(a.alertAt) > seconds(c.Dedup) {
			a.alertAt = now
			go g.alert(c, a.UID, p.Code)
		}
	case p.Status == 429:
		if p.Wait <= 0 {
			p.Wait = int64(max(1, min(c.SoftMax, c.Soft*factor)))
		}
		if key != "" {
			d.RateUntil = max(d.RateUntil, a.modelCooldowns[key])
		} else {
			d.RateUntil = max(d.RateUntil, now.Unix()+p.Wait+1)
		}
		d.Until = max(d.Until, d.RateUntil)
		event = "limited"
	case p.Status == 401:
		d.Hold = "login"
		event = "login"
	case p.Status == 402:
		d.Hold = "credits"
		event = "credits"
	case p.Status >= 500:
		if d.Failures >= c.Threshold {
			d.Until = max(d.Until, now.Unix()+int64(c.Err))
		}
	default:
		return
	}
	if a.Hold == "" || d.Hold != a.Hold || d.Hold == "login" && permanentAuth(p.Code) {
		d.Reason = p.Code
		d.HeldAt = now.Unix()
	}
	if err := g.saveLocked(a, d); err != nil {
		a.Account = d
		event = "storage_error"
	}
}
func (g *gateway) recoverLocked(a *account, m obj) error {
	if m["confirm"] != true || a.Hold != "review" {
		return errors.New("需要明确确认已核实上游限制解除")
	}
	if a.busy > 0 || a.active > 0 {
		return errors.New("仍有请求处理中")
	}
	d := a.Account
	lock := g.countLocked(a.UID, time.Now())
	lock.Review, lock.Since = "", 0
	if !g.persistLimitsLocked() {
		lock.Review, lock.Since = d.Reason, d.HeldAt
		return errors.New("cannot persist review status")
	}
	d.Hold, d.Reason, d.HeldAt, d.Until, d.Failures = "", "", 0, d.RateUntil, 0
	if err := g.saveLocked(a, d); err != nil {
		lock.Review, lock.Since = a.Reason, a.HeldAt
		g.persistLimitsLocked()
		return err
	}
	g.auditAfterUnlock(&g.budgetMu, obj{"event": "recovered", "account": a.UID, "code": "manual"})
	return nil
}
