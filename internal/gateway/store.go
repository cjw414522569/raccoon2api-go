package gateway

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type obj = map[string]any

const defaultModel = "raccoon-8c4485"
const defaultAlias = "raccoon-chat-ml-5-5"
const imageModel = "raccoon-image-gen"

var images = []string{imageModel, "gpt-image-1", "gpt-image-1-mini", "gpt-image-2", "gpt-image-2.5", "dall-e-2", "dall-e-3"}
var validID = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]{0,95}$`)

func nonce(n int) string {
	b := make([]byte, n)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
func str(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}
func number(v any) float64        { n, _ := strconv.ParseFloat(str(v), 64); return n }
func seconds(n int) time.Duration { return time.Duration(n) * time.Second }
func object(v any) obj            { x, _ := v.(obj); return x }
func list(v any) []any            { x, _ := v.([]any); return x }
func first(m obj, keys ...string) string {
	for _, k := range keys {
		if v := str(m[k]); v != "" {
			return v
		}
	}
	return ""
}
func encode(x any) []byte { b, _ := json.Marshal(x); return b }
func decode(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("invalid trailing JSON")
	}
	return nil
}
func atomicSave(path string, x any) error {
	b, e := json.MarshalIndent(x, "", "  ")
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".state-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	if err := f.Close(); err != nil && e == nil {
		e = err
	}
	if e != nil {
		return e
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		if dir, err := os.Open(filepath.Dir(path)); err == nil {
			_ = dir.Sync()
			_ = dir.Close()
		}
	}
	return nil
}

type ModelLimit struct {
	RPM             int `json:"rpm"`
	MaxConcurrent   int `json:"max_concurrent"`
	CooldownSeconds int `json:"cooldown_seconds"`
}

type Config struct {
	ActivityUID            string            `json:"activity_uid"`
	ActivityUIDs           []string          `json:"activity_uids"`
	AutoDraw               bool              `json:"activity_auto_draw"`
	ActivityAutoDrawAll    bool              `json:"activity_auto_draw_all"`
	GlobalRPM              int               `json:"global_rpm"`
	GlobalHourly           int               `json:"global_hourly_limit"`
	GlobalDaily            int               `json:"global_daily_limit"`
	RPM                    int               `json:"rpm"`
	Daily                  int               `json:"daily_limit"`
	Stop                   bool              `json:"outbound_stopped"`
	Enabled                bool              `json:"enabled"`
	Images                 bool              `json:"images_enabled"`
	Hidden                 bool              `json:"include_upstream_hidden"`
	Aliases                map[string]string `json:"model_aliases"`
	DisabledModels         []string          `json:"disabled_models"`
	LogMaxEntries          int               `json:"log_max_entries"`
	Concurrent             int               `json:"max_concurrent"`
	GlobalConcurrent       int               `json:"global_max_concurrent"`
	ControlReserve         int               `json:"control_reserve"`
	Hourly                 int               `json:"hourly_limit"`
	Busy                   int               `json:"busy_wait_seconds"`
	TTL                    int               `json:"models_ttl_seconds"`
	ModelsRefreshInterval  int               `json:"models_refresh_interval_seconds"`
	Skew                   int               `json:"refresh_skew_seconds"`
	KeepaliveInterval      int               `json:"keepalive_interval_seconds"`
	CreditsInterval        int               `json:"credits_interval_seconds"`
	BalanceCacheTTLSeconds int               `json:"balance_cache_ttl_seconds"`
	CheckinInterval        int               `json:"checkin_interval_seconds"`
	CheckinDailyTime       string            `json:"checkin_daily_time"`
	CheckinHistoryDays     int               `json:"checkin_history_days"`
	CheckinRetryMinutes    int               `json:"checkin_retry_minutes"`
	CheckinMaxAttempts     int               `json:"checkin_max_attempts"`
	Timeout                int               `json:"timeout_seconds"`
	StreamTimeout          int               `json:"stream_timeout_seconds"`
	BodyTimeout            int               `json:"body_timeout_seconds"`
	Heartbeat              int               `json:"stream_heartbeat_seconds"`
	Deadline               int               `json:"chat_deadline_seconds"`
	ImageTimeout           int               `json:"image_timeout_seconds"`
	ImageCost              float64           `json:"image_cost_points"`
	ImageRetries           int               `json:"image_timeout_retries"`
	ImageLimiter           int               `json:"image_limiter_retries"`
	ImageWait              int               `json:"image_limiter_wait_seconds"`
	Soft                   int               `json:"soft_cooldown_seconds"`
	SoftMax                int               `json:"soft_cooldown_max_seconds"`
	Auth                   int               `json:"auth_cooldown_seconds"`
	AuthMax                int               `json:"auth_cooldown_max_seconds"`
	Err                    int               `json:"err_cooldown_seconds"`
	Threshold              int               `json:"err_threshold"`
	Credit                 int               `json:"credit_cooldown_seconds"`
	Restrict               int               `json:"restrict_ttl_seconds"`
	JSONStream             bool              `json:"json_stream_fallback"`
	Failover               bool              `json:"chat_failover"`
	FailoverRetries        int               `json:"chat_failover_retries"`
	FailoverMaxRetries     int               `json:"chat_failover_429_retries"`
	Failover5xx            bool              `json:"chat_failover_5xx"`
	Guard                  bool              `json:"loop_guard"`
	ContextSoftLimitPct    int               `json:"context_soft_limit_pct"`
	ContextSoftLimitTokens int               `json:"context_soft_limit_tokens"`
	Extra                  []string          `json:"chat_extra_fields"`
	AutoClaim              bool              `json:"credits_auto_claim"`
	CheckinAuto            bool              `json:"checkin_auto"`
	CheckinAutoBrowser     bool              `json:"checkin_auto_browser"`
	Callback               string            `json:"callback_base"`
	Webhook                string            `json:"alert_webhook_url,omitempty"`
	HookKind               string            `json:"alert_webhook_kind"`
	Dedup                  int               `json:"alert_dedup_seconds"`

	ModelLimits                map[string]ModelLimit `json:"model_limits,omitempty"`
	ModelDeniedCooldown        int                   `json:"model_denied_cooldown_seconds"`
	AutoRecoveryEnabled        bool                  `json:"auto_recovery_enabled"`
	RecoveryIntervalSeconds    int                   `json:"recovery_interval_seconds"`
	CreditProbeIntervalSeconds int                   `json:"credit_probe_interval_seconds"`
	RecoveryMaxAuthAttempts    int                   `json:"recovery_max_auth_attempts"`
}
type Slot struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`
	Max     int    `json:"max_accounts"`
}
type Settings struct {
	Config Config `json:"raccoon"`
	Slots  []Slot `json:"proxy_slots"`
}

func defaults() Settings {
	return Settings{Slots: []Slot{}, Config: Config{
		AutoRecoveryEnabled:        true,
		RecoveryIntervalSeconds:    defaultRecoveryInterval,
		CreditProbeIntervalSeconds: defaultCreditProbeInterval,
		RecoveryMaxAuthAttempts:    defaultRecoveryAttempts,
		Enabled:                    true,
		CheckinHistoryDays:         14,
		ActivityUIDs:               []string{},
		BalanceCacheTTLSeconds:     300,
		FailoverRetries:            1,
		FailoverMaxRetries:         2,
		ModelDeniedCooldown:        1800,
		GlobalConcurrent:           32, ControlReserve: 4,
		Images: true, Hidden: true, Concurrent: 2, Busy: 10, TTL: 600, Skew: 300, Timeout: 30, StreamTimeout: 600, BodyTimeout: 300, Heartbeat: 15, Deadline: 360, ImageTimeout: 300, ImageWait: 2, Soft: 60, SoftMax: 600, Auth: 60, AuthMax: 1800, Err: 600, Threshold: 3, Credit: 43200, Restrict: 14400, Guard: true, ContextSoftLimitPct: 80, LogMaxEntries: 5000, AutoClaim: false, HookKind: "json", Dedup: 1800, Aliases: map[string]string{}, DisabledModels: []string{},
	}}
}
func (s *Settings) validate() error {
	c := s.Config
	if c.ActivityUID != "" && !validID.MatchString(c.ActivityUID) || c.AutoDraw && len(c.activityIDs()) == 0 {
		return errors.New("请选择有效的活动账号")
	}
	for _, uid := range c.ActivityUIDs {
		if !validID.MatchString(uid) {
			return errors.New("invalid activity_uids")
		}
	}
	if c.CheckinDailyTime != "" {
		if _, err := time.Parse("15:04", c.CheckinDailyTime); err != nil || len(c.CheckinDailyTime) != 5 {
			return errors.New("checkin_daily_time must be HH:MM (00:00–23:59)")
		}
	}
	if c.CheckinHistoryDays < 0 || c.CheckinHistoryDays > 90 {
		return errors.New("checkin_history_days must be 0 or 1–90")
	}
	if min(c.GlobalHourly, c.GlobalRPM, c.GlobalDaily, c.RPM, c.Daily) < 0 {
		return errors.New("request limits must be non-negative integers")
	}
	if c.ModelDeniedCooldown < 0 || c.ModelDeniedCooldown > 86400 {
		return errors.New("model_denied_cooldown_seconds must be between 0 and 86400")
	}
	if c.ModelLimits != nil {
		limits := make(map[string]ModelLimit, len(c.ModelLimits))
		for id, limit := range c.ModelLimits {
			key := modelKey(id)
			if _, duplicate := limits[key]; key == "" || duplicate || min(limit.RPM, limit.MaxConcurrent, limit.CooldownSeconds) < 0 {
				return fmt.Errorf("invalid or duplicate model_limits entry %q", id)
			}
			limits[key] = limit
		}
		s.Config.ModelLimits = limits
	}
	if c.ControlReserve < 0 || c.ControlReserve > 1000 {
		return errors.New("control_reserve must be an integer from 0 to 1000")
	}
	if c.FailoverRetries < 0 || c.FailoverRetries > 10 {
		return errors.New("chat_failover_retries must be an integer from 0 to 10")
	}
	if c.FailoverMaxRetries < 0 || c.FailoverMaxRetries > 10 {
		return errors.New("chat_failover_429_retries must be an integer from 0 to 10")
	}
	if c.GlobalConcurrent < 1 || c.GlobalConcurrent > 1000 || c.Concurrent < 1 || c.Concurrent > 1000 {
		return errors.New("global_max_concurrent and max_concurrent must be integers from 1 to 1000")
	}
	if c.Hourly < 0 || c.Timeout < 1 || c.StreamTimeout < 1 || c.ImageTimeout < 1 || c.Threshold < 1 || c.TTL < 1 || c.ImageRetries > 10 || c.ImageLimiter > 10 || c.ImageCost < 0 || c.Skew < 0 || c.ContextSoftLimitPct < 0 || c.ContextSoftLimitPct > 100 || c.ContextSoftLimitTokens < 0 || c.ContextSoftLimitTokens > 10000000 {
		return errors.New("invalid limits or timeouts")
	}
	if c.LogMaxEntries < 100 || c.LogMaxEntries > 100000 {
		return errors.New("log_max_entries must be an integer from 100 to 100000")
	}
	if (c.CreditsInterval != 0 && (c.CreditsInterval < 60 || c.CreditsInterval > 86400)) ||
		(c.RecoveryIntervalSeconds != 0 && (c.RecoveryIntervalSeconds < 30 || c.RecoveryIntervalSeconds > 86400)) ||
		(c.CreditProbeIntervalSeconds != 0 && (c.CreditProbeIntervalSeconds < 60 || c.CreditProbeIntervalSeconds > 86400)) ||
		c.RecoveryMaxAuthAttempts < 0 || c.RecoveryMaxAuthAttempts > 10 ||
		(c.ModelsRefreshInterval != 0 && (c.ModelsRefreshInterval < 60 || c.ModelsRefreshInterval > 86400)) ||
		(c.KeepaliveInterval != 0 && (c.KeepaliveInterval < 15 || c.KeepaliveInterval > 86400)) ||
		(c.CheckinInterval != 0 && (c.CheckinInterval < 15 || c.CheckinInterval > 86400)) ||
		(c.CheckinRetryMinutes != 0 && (c.CheckinRetryMinutes < 1 || c.CheckinRetryMinutes > 1440)) ||
		(c.CheckinMaxAttempts != 0 && (c.CheckinMaxAttempts < 1 || c.CheckinMaxAttempts > 20)) ||
		c.BalanceCacheTTLSeconds < 0 || c.BalanceCacheTTLSeconds > 86400 {
		return errors.New("invalid maintenance schedule settings")
	}
	for _, id := range c.DisabledModels {
		if strings.TrimSpace(id) == "" {
			return errors.New("disabled_models contains empty model ID")
		}
	}
	var v obj
	_ = decode(encode(c), &v)
	for k, n := range v {
		if strings.HasSuffix(k, "_seconds") || strings.HasSuffix(k, "_retries") {
			if number(n) < 0 || number(n) > 31536000 {
				return errors.New("invalid " + k)
			}
		}
	}
	for _, raw := range []string{c.Webhook, c.Callback} {
		if raw != "" {
			u, e := url.Parse(raw)
			if e != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
				return errors.New("invalid service URL")
			}
		}
	}
	seen := map[string]bool{}
	for _, p := range s.Slots {
		u, e := parseExpandedProxyURL(p.URL, "0123456789ab")
		if !validID.MatchString(p.ID) || seen[p.ID] || p.Max < 0 || e != nil || u == nil || u.Hostname() == "" || u.Port() == "" || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return errors.New("invalid proxy slot or duplicate id")
		}
		switch u.Scheme {
		case "http", "https", "socks5", "socks5h":
		default:
			return errors.New("invalid proxy scheme")
		}
		seen[p.ID] = true
	}
	return nil
}

type Account struct {
	extra       map[string]json.RawMessage
	pending     string
	pendingAt   int64
	rejected    string
	RPM         int      `json:"rpm"`
	Daily       int      `json:"daily_limit"`
	Hold        string   `json:"hold,omitempty"`
	HeldAt      int64    `json:"held_at,omitempty"`
	RateUntil   int64    `json:"rate_until,omitempty"`
	UID         string   `json:"uid"`
	Name        string   `json:"nickname"`
	Access      string   `json:"access_token"`
	Refresh     string   `json:"refresh_token,omitempty"`
	Office      string   `json:"office_identity,omitempty"`
	Phone       string   `json:"phone,omitempty"`
	JetID       string   `json:"jet_id,omitempty"`
	JetRef      string   `json:"jet_ref,omitempty"`
	Created     int64    `json:"created_at,omitempty"`
	Exp         int64    `json:"expires_at"`
	UA          string   `json:"user_agent"`
	Slot        string   `json:"proxy_slot"`
	Disabled    bool     `json:"disabled"`
	TasksOff    bool     `json:"tasks_disabled"`
	Note        string   `json:"note"`
	Group       string   `json:"group"`
	Weight      int      `json:"weight"`
	Concurrent  int      `json:"max_concurrent"` // Zero inherits the current per-account default.
	Reserve     float64  `json:"reserve_credits"`
	Block       []string `json:"disabled_models"`
	Balance     obj      `json:"balance,omitempty"`
	CreditAt    int64    `json:"credit_at,omitempty"`
	Until       int64    `json:"cooldown_until"`
	Reason      string   `json:"reason"`
	Failures    int      `json:"failures"`
	Claim       string   `json:"checkin_status,omitempty"`
	LoginBonus  string   `json:"login_bonus_status,omitempty"`
	DeviceState string   `json:"device_state,omitempty"`
	DeviceID    string   `json:"client_device_id,omitempty"`
}

// gateway.mu protects mutable account state. Network traffic and budget syncs run outside it.
type account struct {
	// Immutable identity also available when there is no lock on the mutable snapshot.
	UID string
	Account
	refreshMu, catalogMu, claimMu, billMu, balanceMu sync.Mutex
	balanceBackoff                                   time.Time
	balanceFailure                                   *problem
	models                                           map[string]obj
	fetched, refreshed                               time.Time
	busy                                             int
	calls                                            []time.Time
	picks                                            int64
	modelCooldowns                                   map[string]int64
	lastModelLimit                                   time.Time
	rateErrCount                                     int
	recent429                                        []time.Time
	lastUsed                                         time.Time
	version                                          uint64
	confirmed                                        string // digest of the IAM token confirmed for this session
	alertAt                                          time.Time
	storageError                                     bool
	recovery                                         *recoveryRun
	recoveryAttempts                                 int
	nextRecoveryAt, lastRecoveredAt                  int64
	lastRecoveryReason                               string
	imagePending                                     float64
	imageReservations                                int
	imageVersion                                     uint64
	active, controls                                 int
	catalogFinished                                  time.Time
	catalogErr                                       *problem
}
type affinity struct {
	uid   string
	until time.Time
}

type stateMutex struct {
	sync.Mutex
	afterUnlock []func()
}

func (mu *stateMutex) Unlock() {
	pending := mu.afterUnlock
	mu.afterUnlock = nil
	mu.Mutex.Unlock()
	for _, run := range pending {
		run()
	}
}

func (g *gateway) auditAfterUnlock(mu *stateMutex, event obj) {
	mu.afterUnlock = append(mu.afterUnlock, func() { g.audit(event) })
}

type gateway struct {
	responses                                              responseCache
	community                                              string
	activity                                               activityWorker
	budgetMu                                               stateMutex // always before mu, serializes the journal and review checkpoints
	queueMu                                                sync.Mutex
	budgetQueue                                            []*reservation
	flushing                                               bool
	checkpointPending                                      bool // budgetMu: retry cleanup after a committed snapshot
	usageIndex                                             *accountIndex
	risks                                                  []obj
	currentRisks                                           int
	auditDiskLines                                         int
	limits                                                 map[string]*counter
	auditMu                                                sync.RWMutex
	budgetError, auditError                                bool
	active, controls                                       int
	capacityChanged                                        chan struct{}
	modelUsage                                             map[string]*modelUsage
	outbound                                               map[*permit]struct{}
	mu                                                     stateMutex
	dir, origin, llm, auth, points, points2, key, password string
	cfg                                                    Settings
	accounts                                               map[string]*account
	clients                                                map[string]*http.Client
	stats                                                  map[string]*metric
	sessions                                               map[string]time.Time
	sessionSeen                                            map[string]time.Time
	sessionUsage                                           map[string]sessionContextUsage
	sessionFileMu                                          sync.Mutex
	sticky                                                 map[string]affinity
	stickySweepAt                                          time.Time
	oauth                                                  map[string]*login
	smsSent                                                map[string]time.Time
	handlers                                               chan struct{}
	inflight                                               int
	callbackPort                                           int
	journal                                                sync.Mutex
	usageRows                                              []obj
	usageDiskLines                                         int
	logMax                                                 atomic.Int64
	jobs                                                   jobCenter
	attempts                                               map[string][]time.Time
	replenishOnce                                          sync.Once
	replenish                                              *replenishState
	convOnce                                               sync.Once
	convs                                                  *convTracker
	checkinTrack                                           map[string]checkinRecord
	checkinWriter                                          sync.Mutex
	checkinDays                                            []checkinDaySummary
	maintLast                                              map[string]time.Time
	claimTickets                                           map[string]claimTicket
}

func newGateway(dir string) (*gateway, error) {
	dir = filepath.Clean(dir)
	g := &gateway{
		limits: map[string]*counter{}, outbound: map[*permit]struct{}{},
		dir: dir, origin: base("WB_RACCOON_ORIGIN", "https://xiaohuanxiong.com"),
		callbackPort: envInt("RACCOON_PORT", 8788),
		key:          os.Getenv("RACCOON_API_KEY"), password: os.Getenv("RACCOON_ADMIN_PASSWORD"),
		cfg: defaults(), accounts: map[string]*account{}, clients: map[string]*http.Client{},
		stats: map[string]*metric{}, sessions: map[string]time.Time{}, sessionSeen: map[string]time.Time{}, sessionUsage: map[string]sessionContextUsage{}, sticky: map[string]affinity{},
		oauth: map[string]*login{}, attempts: map[string][]time.Time{}, smsSent: map[string]time.Time{}, claimTickets: map[string]claimTicket{},
		handlers: make(chan struct{}, envInt("RACCOON_MAX_HANDLERS", 96)),
	}
	// Existing installations may have configured only the environment variable.
	g.cfg.Config.GlobalConcurrent = envInt("RACCOON_MAX_CONCURRENT_CHAT", g.cfg.Config.GlobalConcurrent)
	g.community = "https://community.xiaohuanxiong.com"
	if g.origin != "https://xiaohuanxiong.com" {
		g.community = g.origin
	}
	g.llm = base("WB_RACCOON_LLM_BASE", g.origin+"/api/web/llm/v2")
	g.auth = base("WB_RACCOON_AUTH_BASE", g.origin+"/api/web/auth/v1")
	g.points = base("WB_RACCOON_POINTS_BASE", g.origin+"/api/web/points/v1")
	g.points2 = base("WB_RACCOON_POINTS_V2_BASE", g.origin+"/api/web/points/v2")
	for _, v := range []string{g.origin, g.llm, g.auth, g.points, g.points2} {
		u, e := url.Parse(v)
		if e != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
			return nil, errors.New("invalid upstream URL")
		}
	}
	path := filepath.Join(dir, "raccoon")
	if e := os.MkdirAll(path, 0700); e != nil {
		return nil, e
	}
	settings := filepath.Join(dir, "settings.json")
	if b, e := os.ReadFile(settings); e == nil {
		// Existing installations keep their original aggregate outbound cap
		// until the administrator explicitly opts in to extra control slots.
		g.cfg.Config.ControlReserve = 0
		var existing obj
		if decode(b, &existing) == nil {
			if err := checkSettingsKeys(existing); err != nil {
				log.Printf("settings.json migration warning: %v", err)
			}
		}
		if e = decode(b, &g.cfg); e != nil {
			return nil, e
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	} else if e = atomicSave(settings, g.cfg); e != nil {
		return nil, e
	}
	if n, e := strconv.Atoi(os.Getenv("RACCOON_CHAT_DEADLINE_SECONDS")); e == nil {
		g.cfg.Config.Deadline = n
	}
	g.cfg.Config.ActivityUIDs = normalizeActivityIDs(g.cfg.Config.ActivityUIDs)
	if e := g.cfg.validate(); e != nil {
		return nil, e
	}
	g.logMax.Store(int64(g.cfg.Config.LogMaxEntries))
	if err := g.recoverBindings(); err != nil {
		return nil, err
	}
	if err := g.loadLimits(); err != nil {
		return nil, err
	}
	if err := g.loadFeihuConfig(); err != nil {
		g.feihuState().configErr = err
		log.Printf("飞狐配置无效，已停止飞狐功能: %v", err)
	}
	entries, e := os.ReadDir(path)
	if e != nil {
		return nil, e
	}
	g.usageIndex = newAccountIndex(nil)
	for _, f := range entries {
		if !strings.HasSuffix(f.Name(), ".json") || f.Name() == "state.json" || f.Name() == "provider-catalog.json" {
			continue
		}
		if !f.Type().IsRegular() {
			return nil, errors.New("invalid account file")
		}
		b, e := os.ReadFile(filepath.Join(path, f.Name()))
		if e != nil {
			return nil, e
		}
		var a Account
		if decodeAccountFile(b, &a) != nil || a.UID+".json" != f.Name() {
			return nil, fmt.Errorf("invalid account %s", f.Name())
		}
		original := a
		if a.Hold == "" && restricted(a.Reason) && a.Until > time.Now().Unix() {
			a.Hold = "review"
			a.HeldAt = time.Now().Unix()
		}
		if err := g.validateAccountLocked(&a); err != nil {
			return nil, err
		}
		if lock := g.limits[a.UID]; lock != nil && lock.Review != "" {
			a.Hold, a.Reason, a.HeldAt = "review", lock.Review, lock.Since
		}
		if !reflect.DeepEqual(original, a) {
			if err := saveAccountFile(g.path(a.UID), a); err != nil {
				return nil, err
			}
		}
		g.accounts[a.UID] = &account{UID: a.UID, Account: a, version: 1}
		rememberRecentUA(a.UA)
		g.usageIndex.add(g.accounts[a.UID].Account)
	}
	g.usageIndex = nil
	g.loadRiskHistory()
	g.loadCheckinHistory()
	g.loadUsage()
	g.loadSessions()
	g.loadAdminSessions()
	return g, nil
}
func (g *gateway) path(id string) string { return filepath.Join(g.dir, "raccoon", id+".json") }
func (g *gateway) config() Config        { g.mu.Lock(); defer g.mu.Unlock(); return g.cfg.Config }
func (g *gateway) all() []*account {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]*account, 0, len(g.accounts))
	for _, a := range g.accounts {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out
}
func jwt(token string) obj {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	b, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var m obj
	_ = decode(b, &m)
	return m
}
func expiry(exp int64, at string) int64 {
	if exp == 0 {
		exp = int64(number(jwt(at)["exp"]))
	}
	if exp > 1e11 {
		exp /= 1000
	}
	return exp
}
func (g *gateway) uaInUseLocked(uid, ua string) bool {
	ua = strings.TrimSpace(ua)
	if idx := g.usageIndex; idx != nil {
		return idx.conflicts("ua", strings.ToLower(ua), uid)
	}
	for id, acct := range g.accounts {
		if id != uid && strings.EqualFold(ua, strings.TrimSpace(acct.UA)) {
			return true
		}
	}
	return false
}

func (g *gateway) uniqueUALocked(uid string, generate func() string) (string, error) {
	for attempt := 0; attempt < 100; attempt++ {
		if ua := generate(); !g.uaInUseLocked(uid, ua) {
			return ua, nil
		}
	}
	return "", errors.New("cannot generate unique user_agent")
}

func (g *gateway) saveLocked(a *account, d Account) error {
	if isLegacyGatewayUA(d.UA) {
		ua, err := g.uniqueUALocked(d.UID, randomElectronUA)
		if err != nil {
			return err
		}
		d.UA = ua
	}
	if d.pending != "" && (d.Refresh == "" || d.pending != digest(d.Refresh)) {
		d.pending = ""
		d.pendingAt = 0
	}
	if d.pending == "" || d.rejected != "" && d.rejected != digest(d.Access) {
		d.rejected = ""
	}
	if e := saveAccountFile(g.path(d.UID), d); e != nil {
		a.storageError = true
		return errors.New("cannot persist account")
	}
	a.storageError = false
	if a.Hold != d.Hold || d.Hold == "" && d.Failures == 0 && d.Reason == "" {
		a.recoveryAttempts, a.nextRecoveryAt = 0, 0
	}
	if a.Access != d.Access || a.Office != d.Office || a.UA != d.UA {
		a.catalogErr = nil
	}
	if a.UA != d.UA {
		a.version++
	}
	a.Account = d
	return nil
}
func reservedAccountName(id string) bool {
	stem, _, _ := strings.Cut(strings.ToUpper(id), ".")
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return len(stem) == 4 && (stem[:3] == "COM" || stem[:3] == "LPT") && stem[3] >= '1' && stem[3] <= '9'
}

func (g *gateway) validateAccountLocked(d *Account) error {
	if d.RPM < 0 || d.Daily < 0 {
		return errors.New("invalid account request limits")
	}
	if d.Created <= 0 {
		d.Created = time.Now().UnixMilli()
	}
	if strings.ContainsAny(d.Office, "\r\n") || len(d.Refresh) > 16384 || strings.ContainsAny(d.Refresh, "\r\n") {
		return errors.New("invalid credential fields")
	}
	if d.Concurrent < 0 || d.Concurrent > 1000 {
		return errors.New("account max_concurrent must be from 0 to 1000")
	}
	if !validID.MatchString(d.UID) || runtime.GOOS == "windows" && reservedAccountName(d.UID) || !filepath.IsLocal(d.UID+".json") || strings.EqualFold(d.UID, "state") || strings.EqualFold(d.UID, "provider-catalog") || d.Access == "" || len(d.Access) > 16384 || strings.ContainsAny(d.Access, "\r\n") {
		return errors.New("invalid uid or access_token")
	}
	if d.UA == "" || isLegacyGatewayUA(d.UA) {
		ua, err := g.uniqueUALocked(d.UID, randomElectronUA)
		if err != nil {
			return err
		}
		d.UA = ua
	} else if g.uaInUseLocked(d.UID, d.UA) {
		return errors.New("user_agent already assigned")
	}
	if len(d.UA) > 256 || strings.IndexFunc(d.UA, func(r rune) bool { return r < 32 || r > 126 }) >= 0 || strings.TrimSpace(d.UA) == "" {
		return errors.New("invalid user_agent")
	}
	if runtime.GOOS == "windows" {
		if idx := g.usageIndex; idx != nil {
			if idx.conflicts("id", strings.ToLower(d.UID), d.UID) {
				return errors.New("account filename already in use")
			}
		} else {
			for id := range g.accounts {
				if id != d.UID && strings.EqualFold(id, d.UID) {
					return errors.New("account filename already in use")
				}
			}
		}
	}
	if d.Weight == 0 {
		d.Weight = 1
	}
	if d.Weight < 1 || d.Weight > 100 || d.Reserve < 0 {
		return errors.New("invalid weight or reserve")
	}
	d.Exp = expiry(d.Exp, d.Access)
	if err := g.assignLocked(d); err != nil {
		return err
	}
	// Only route changes need to wait for outstanding requests. Credentials
	// use versioned snapshots; an old refresh cannot overwrite a new login.
	if a := g.accounts[d.UID]; a != nil && (a.busy > 0 || a.active > 0) && (a.Slot != d.Slot || a.UA != d.UA) {
		return errors.New("account in use")
	}
	return nil
}
func (g *gateway) putLocked(d Account) error {
	if e := g.validateAccountLocked(&d); e != nil {
		return e
	}
	return g.commitAccountLocked(d)
}
func (g *gateway) commitAccountLocked(d Account) error {
	a := g.accounts[d.UID]
	if a == nil {
		a = &account{UID: d.UID, picks: g.initialPicksLocked(d.Weight)}
	}
	if lock := g.limits[d.UID]; lock != nil && lock.Review != "" {
		d.Hold = "review"
		d.Reason = lock.Review
		d.HeldAt = lock.Since
	}
	credentialsChanged := a.Access != d.Access || a.Refresh != d.Refresh || a.Office != d.Office
	version := a.version
	invalidate := credentialsChanged || a.UA != d.UA || a.Slot != d.Slot
	restored := a.Hold == "login" && d.Hold == ""
	if e := g.saveLocked(a, d); e != nil {
		return e
	}
	if restored {
		g.auditAfterUnlock(&g.mu, obj{"event": "recovered", "account": a.UID, "code": "reauthorized"})
	}
	if credentialsChanged {
		a.recoveryAttempts, a.nextRecoveryAt = 0, 0
		a.refreshed = time.Time{}
		a.confirmed = ""
	}
	if invalidate {
		a.version = version + 1
		a.catalogErr = nil
		a.catalogFinished = time.Time{}
		a.models = nil
		a.fetched = time.Time{}
	}
	g.accounts[d.UID] = a
	return nil
}
func (g *gateway) assignLocked(a *Account) error {
	if len(g.cfg.Slots) == 0 && a.Slot == "" {
		return nil
	}
	counts := map[string]int{}
	if g.usageIndex != nil {
		for _, s := range g.cfg.Slots {
			counts[s.ID] = g.usageIndex.slots[s.ID]
		}
		if old := g.accounts[a.UID]; old != nil && !old.Disabled {
			counts[old.Slot]--
		}
	} else {
		for id, x := range g.accounts {
			if id != a.UID && !x.Disabled {
				counts[x.Slot]++
			}
		}
	}
	best := ""
	for _, p := range g.cfg.Slots {
		if a.Slot != "" && p.ID != a.Slot {
			continue
		}
		if !p.Enabled && a.Slot == "" || (!a.Disabled && p.Max > 0 && counts[p.ID] >= p.Max) {
			continue
		}
		if best == "" || counts[p.ID] < counts[best] {
			best = p.ID
		}
	}
	if best == "" {
		return errors.New("proxy not found or no capacity")
	}
	a.Slot = best
	return nil
}
