package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
	"github.com/google/uuid"
)

type healthRuntime struct {
	ctx            context.Context
	mu             sync.Mutex
	cancel         context.CancelFunc
	wg             sync.WaitGroup
	sessions       sync.Map
	alertTransport http.RoundTripper
	mailTestMu     sync.Mutex
	lastMailTest   time.Time
	mailTestSender func(context.Context, string) error
	detectorMu     sync.Mutex
	detector       *lmfpd.Detector
}

type qualityPolicy struct {
	Enabled      bool     `json:"enabled"`
	Models       []string `json:"models"`
	Fingerprint  bool     `json:"fingerprint"`
	Ability      bool     `json:"ability"`
	Minutes      int      `json:"minutes"`
	RetryMinutes int      `json:"retry_minutes"`
	Confidence   int      `json:"confidence"`
	Pass         int      `json:"pass"`
	Drop         int      `json:"drop"`
	Cap          int      `json:"cap"`
	Version      int64    `json:"version"`
}

func defaultQualityPolicy() qualityPolicy {
	return qualityPolicy{Models: []string{}, Fingerprint: true, Ability: true, Minutes: 360, RetryMinutes: 10, Confidence: 75, Pass: 60, Drop: 40, Cap: -2}
}
func (p qualityPolicy) validate() error {
	if p.Minutes < 1 || p.Minutes > 43200 || p.Confidence < 1 || p.Confidence > 100 || p.Pass < 0 || p.Pass > 100 || p.Drop < 1 || p.Drop > 100 {
		return validationError("请输入有效周期（1–43200 分钟）和检测阈值")
	}
	if p.RetryMinutes < 0 || p.RetryMinutes > 43200 {
		return validationError("请输入有效异常重试间隔（0–43200 分钟，0 表示关闭主动重试）")
	}
	if err := validateCodexManualPriority(p.Cap); err != nil {
		return err
	}
	if p.Enabled && (!(p.Fingerprint || p.Ability) || len(p.Models) == 0) {
		return validationError("请至少选择一个模型和检测项")
	}
	seen := map[string]bool{}
	for _, m := range p.Models {
		if strings.TrimSpace(m) != m || m == "" || len(m) > 200 || strings.ContainsAny(m, "$\r\n\x00") || seen[m] {
			return validationError("检测模型无效或重复")
		}
		seen[m] = true
	}
	return nil
}

type healthIncident struct {
	Phase   string `json:"phase"`
	Streak  int    `json:"streak"`
	History []int  `json:"history,omitempty"`
	Last    int64  `json:"last"`
	Reason  string `json:"reason,omitempty"`
}
type guardState struct {
	Auth           string                    `json:"auth,omitempty"`
	QualityRestore bool                      `json:"quality_restore,omitempty"`
	OwnPause       bool                      `json:"own_pause,omitempty"`
	Base           *int                      `json:"base"`
	Saved          bool                      `json:"saved"`
	Applied        *int                      `json:"applied"`
	SyncError      string                    `json:"sync_error,omitempty"`
	LastRefresh    int64                     `json:"last_refresh,omitempty"`
	Incidents      map[string]healthIncident `json:"incidents"`
}
type codexHealth struct {
	Name      string        `json:"name"`
	Scope     string        `json:"scope"`
	Policy    qualityPolicy `json:"policy"`
	State     guardState    `json:"state"`
	Next      int64         `json:"next_due"`
	Pending   int64         `json:"pending"`
	Latest    *qualityRun   `json:"latest_run,omitempty"`
	LastCheck *qualityRun   `json:"last_check,omitempty"`
	Blocked   string        `json:"blocked,omitempty"`
}

func healthDigest(s ...string) string {
	v := sha256.Sum256([]byte(strings.Join(s, "\x00")))
	return hex.EncodeToString(v[:])
}
func healthInstance(cfg AppConfig) string {
	return healthDigest(strings.TrimRight(cfg.Collector.CLIProxyURL, "/"))
}
func healthAccountID(item map[string]any) string {
	id, _ := item["id_token"].(map[string]any)
	return keeperFirstString(item["account_id"], id["chatgpt_account_id"], id["account_id"])
}
func healthScope(cfg AppConfig, item map[string]any) string {
	return healthDigest(healthInstance(cfg), "codex", keeperFirstString(item["id"], item["name"]), healthAccountID(item), keeperFirstString(item["user_id"], item["email"], item["account"]))
}
func healthIndex(item map[string]any) string {
	return keeperFirstString(item["auth_index"], item["authIndex"])
}
func healthLoginRequired(item map[string]any) bool {
	return keeperString(item["recovery_stage"]) == "sign_in_required" || keeperBool(item["requires_sign_in"]) || keeperBool(item["reauth_required"]) || strings.HasSuffix(keeperString(item["renewal_state"]), "sign_in_required")
}
func (a *App) healthRequest(ctx context.Context, cfg AppConfig, method, path string, q url.Values, body any) ([]byte, error) {
	client := httpClient(time.Duration(cfg.CodexKeeper.CPATimeoutSeconds) * time.Second)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, payload, err := doJSON(ctx, client, method, makeURL(cfg.Collector.CLIProxyURL, "/v8/management/"+path, q), managementHeaders(cfg.Collector.ManagementKey), body)
	if err != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp != nil {
			if resp.StatusCode == 401 {
				return nil, errHealthManagementAuth
			}
			if resp.StatusCode == 404 || resp.StatusCode == 405 {
				return nil, appError("unsupported", 422, "当前 CPA 未提供所需的 V8 接口")
			}
		}
		return nil, appError("core_unavailable", 502, "CPA 请求未确认，请检查连接和接口兼容性")
	}
	return payload, nil
}

var errHealthManagementAuth = appError("core_auth", 502, "CPA 管理认证失败，请检查管理密钥")

func (a *App) healthCredentials(ctx context.Context, cfg AppConfig) ([]map[string]any, error) {
	data, err := a.healthRequest(ctx, cfg, http.MethodGet, "credentials", nil, nil)
	if err != nil {
		return nil, err
	}
	var v any
	if json.Unmarshal(data, &v) != nil {
		return nil, validationError("CPA 凭证响应无效")
	}
	return extractKeeperObjects(v, []string{"files", "credentials", "items", "data", "value"}), nil
}

// Targeted operations must never fall back to a file name as an auth index.
func healthTarget(items []map[string]any, name, index string) (map[string]any, error) {
	var found map[string]any
	for _, v := range items {
		if (name != "" && keeperString(v["name"]) != name) || (index != "" && healthIndex(v) != index) {
			continue
		}
		if found != nil {
			return nil, conflictError("凭证匹配不唯一")
		}
		found = v
	}
	if found == nil || !keeperIsCodexProvider(keeperCredentialProvider(found)) || keeperBool(found["runtime_only"]) || healthIndex(found) == "" || keeperString(found["name"]) == "" || keeperString(found["account_type"]) == "api_key" {
		return nil, validationError("找不到可定位的 Codex OAuth 凭证")
	}
	for _, v := range items {
		if healthIndex(v) == healthIndex(found) && keeperString(v["name"]) != keeperString(found["name"]) {
			return nil, conflictError("凭证索引重复")
		}
	}
	if _, ok := found["disabled"].(bool); !ok {
		return nil, validationError("CPA 未返回停用状态")
	}
	return found, nil
}
func (a *App) liveHealthTarget(ctx context.Context, cfg AppConfig, name, scope string) (map[string]any, error) {
	items, err := a.healthCredentials(ctx, cfg)
	if err != nil {
		return nil, err
	}
	v, err := healthTarget(items, name, "")
	if err == nil && scope != "" && healthScope(cfg, v) != scope {
		return nil, conflictError("凭证身份已变化，请重新核对")
	}
	return v, err
}

type healthScanner interface{ Scan(...any) error }

const healthCols = "auth_name,scope,settings,state_json,next_due,pending"

func scanHealth(row healthScanner, extra ...any) (*codexHealth, error) {
	var h codexHealth
	var p, s string
	if err := row.Scan(append([]any{&h.Name, &h.Scope, &p, &s, &h.Next, &h.Pending}, extra...)...); err != nil {
		return nil, err
	}
	h.Policy = defaultQualityPolicy()
	if err := json.Unmarshal([]byte(p), &h.Policy); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(s), &h.State); err != nil {
		return nil, err
	}
	if h.State.Incidents == nil {
		h.State.Incidents = map[string]healthIncident{}
	}
	return &h, nil
}
func (a *App) storedHealth(ctx context.Context, name string) (*codexHealth, error) {
	h, err := scanHealth(a.db.QueryRowContext(ctx, "SELECT "+healthCols+" FROM codex_health WHERE auth_name = ?", name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return h, err
}
func (a *App) targetHealth(ctx context.Context, cfg AppConfig, item map[string]any) (*codexHealth, error) {
	name := keeperString(item["name"])
	scope := healthScope(cfg, item)
	h, err := a.storedHealth(ctx, name)
	if err != nil {
		return nil, err
	}
	if h == nil || h.Scope != scope {
		return &codexHealth{Name: name, Scope: scope, Policy: defaultQualityPolicy(), State: guardState{Incidents: map[string]healthIncident{}}}, nil
	}
	return h, nil
}

type healthNotice struct{ Kind, Message string }

func (a *App) saveHealth(ctx context.Context, h *codexHealth, notices ...healthNotice) error {
	p, err := json.Marshal(h.Policy)
	if err != nil {
		return err
	}
	s, err := json.Marshal(h.State)
	if err != nil {
		return err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO codex_health (auth_name,scope,settings,state_json,next_due,pending,updated_at) VALUES (?,?,?,?,?,?,?)
 ON CONFLICT(auth_name) DO UPDATE SET scope=excluded.scope,settings=excluded.settings,state_json=excluded.state_json,next_due=excluded.next_due,pending=excluded.pending,updated_at=excluded.updated_at`, h.Name, h.Scope, string(p), string(s), h.Next, h.Pending, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	for _, n := range notices {
		if err := queueHealthAlert(ctx, tx, h.Scope, uuid.NewString(), n); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s guardState) restricted() bool {
	for _, i := range s.Incidents {
		switch i.Phase {
		case "checking", "degraded", "pending", "observing":
			return true
		}
	}
	return false
}
func (h *codexHealth) limit(priority *int) *int {
	if h != nil && h.State.restricted() && keeperEffectivePriority(priority) > h.Policy.Cap {
		return &h.Policy.Cap
	}
	return priority
}
func priorityEqual(a, b *int) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
func (h *codexHealth) capture(item map[string]any, p *codexQuotaPolicy) {
	if h.State.Saved {
		return
	}
	h.State.Base = keeperIntPtr(item["priority"])
	if p.Paused {
		h.State.Base = p.PreviousPriority
	}
	if p.ManualPriority != nil {
		h.State.Base = p.ManualPriority
	}
	h.State.Saved = true
}

// A same-name file on a different Core instance must never inherit an active cap.
func (a *App) activeHealth(ctx context.Context, cfg AppConfig, name string) (*codexHealth, error) {
	h, err := a.storedHealth(ctx, name)
	if err != nil || h == nil {
		return h, err
	}
	if h.State.Saved || h.State.Auth != "" || h.State.restricted() {
		if _, err = a.liveHealthTarget(ctx, cfg, name, h.Scope); err != nil {
			return nil, err
		}
	}
	return h, nil
}
func (a *App) guardedPriority(ctx context.Context, cfg AppConfig, name string, base *int) (*int, error) {
	h, err := a.activeHealth(ctx, cfg, name)
	if err != nil {
		return nil, err
	}
	return h.limit(base), nil
}
func (a *App) healthBlocks(ctx context.Context, name string) bool {
	h, err := a.storedHealth(ctx, name)
	return err != nil || h != nil && h.State.Auth != ""
}

// Called under the per-credential lock. Write the intent before remote effects.
// A successful PATCH is not proof that the runtime has adopted a change.
func (a *App) reconcileHealth(ctx context.Context, cfg AppConfig, h *codexHealth, events ...healthNotice) error {
	if cfg.CodexKeeper.DryRun {
		return nil
	}
	item, err := a.liveHealthTarget(ctx, cfg, h.Name, h.Scope)
	if err != nil {
		return a.deferHealth(ctx, h, events)
	}
	p, err := a.getCodexQuotaPolicy(ctx, h.Name)
	if err != nil {
		return err
	}
	cd, err := a.getKeeperCooldown(ctx, h.Name)
	if err != nil {
		return err
	}
	s := &h.State
	disabled := keeperBool(item["disabled"])
	blocked := p.ManualDisabled || p.Paused || cd != nil
	if s.Auth == "required" && !disabled && !blocked {
		s.OwnPause = true
	}
	if !s.Saved && (s.Auth != "" || s.restricted()) {
		h.capture(item, p)
	}
	if s.Saved && p.ManualPriority != nil {
		s.Base = p.ManualPriority
	}
	want := h.limit(s.Base)
	if p.Paused {
		low := -1
		want = &low
	}
	h.Pending = time.Now().Add(time.Minute).UnixMilli()
	if err := a.saveHealth(ctx, h, events...); err != nil {
		return err
	}
	fail := func() error { return a.deferHealth(ctx, h, nil) }
	read := func() bool { item, err = a.liveHealthTarget(ctx, cfg, h.Name, h.Scope); return err == nil }
	if (s.Auth == "required" || blocked) && !disabled {
		if a.setKeeperRemoteDisabled(ctx, cfg, h.Name, true) != nil || !read() || !keeperBool(item["disabled"]) {
			return fail()
		}
		disabled = true
		if s.OwnPause {
			_ = a.recordKeeperDisabledSource(ctx, h.Name, "codex", "automatic")
		}
	}
	current := keeperIntPtr(item["priority"])
	if s.Saved && !priorityEqual(want, current) {
		if s.Applied != nil && !priorityEqual(current, s.Applied) && !priorityEqual(current, s.Base) && !p.Paused && s.Auth == "" {
			return fail()
		}
		if a.setKeeperRemotePriority(ctx, cfg, h.Name, want) != nil || !read() || !priorityEqual(want, keeperIntPtr(item["priority"])) {
			return fail()
		}
	}
	s.Applied = want
	var resolved []healthNotice
	if s.Auth == "verified" {
		if healthLoginRequired(item) {
			return fail()
		}
		if s.OwnPause && !blocked && p.CredentialBlocked {
			return fail()
		}
		if s.OwnPause && !blocked && keeperBool(item["disabled"]) {
			if a.setKeeperRemoteDisabled(ctx, cfg, h.Name, false) != nil || !read() || keeperBool(item["disabled"]) || !priorityEqual(want, keeperIntPtr(item["priority"])) {
				return fail()
			}
			_ = a.recordKeeperDisabledSource(ctx, h.Name, "codex", "")
		}
		now := dbTime(time.Now())
		if _, err = a.db.ExecContext(ctx, `UPDATE codex_keeper_auth_states SET auth_index=?, last_status_code=200,last_error=NULL,latest_action=?,last_healthy_at=?,last_checked_at=? WHERE auth_name=?`, healthIndex(item), "重授权已核验", now, now, h.Name); err != nil {
			return err
		}
		s.Auth = ""
		s.OwnPause = false
		resolved = append(resolved, healthNotice{"auth_recovered", "授权已恢复，已核对其余调度限制"})
	}
	if !s.restricted() && s.Auth == "" && s.Saved {
		if s.QualityRestore {
			resolved = append(resolved, healthNotice{"quality_recovered", "模型质量限制已解除，优先级已核对"})
		}
		s.QualityRestore = false
		s.Saved = false
		s.Applied = nil
		s.Base = nil
	}
	s.SyncError = ""
	h.Pending = 0
	_, err = a.db.ExecContext(ctx, `UPDATE codex_keeper_auth_states SET disabled=?, priority=?, updated_at=? WHERE auth_name=?`, keeperBool(item["disabled"]), keeperIntPtr(item["priority"]), dbTime(time.Now()), h.Name)
	if err != nil {
		return err
	}
	return a.saveHealth(ctx, h, resolved...)
}
func (a *App) deferHealth(ctx context.Context, h *codexHealth, events []healthNotice) error {
	if h.State.SyncError == "" {
		events = append(events, healthNotice{"failure", "同步未确认，请检查 CPA 连接、目标身份和调度状态"})
	}
	h.State.SyncError = "同步未确认"
	h.Pending = time.Now().Add(time.Minute).UnixMilli()
	if err := a.saveHealth(ctx, h, events...); err != nil {
		return err
	}
	return conflictError("凭证状态同步未确认，将自动复查")
}
func (a *App) requireLogin(ctx context.Context, cfg AppConfig, h *codexHealth) error {
	var events []healthNotice
	if h.State.Auth != "required" {
		events = append(events, healthNotice{"auth", "需要重新授权，正在暂停该凭证"})
	}
	h.State.Auth = "required"
	return a.reconcileHealth(ctx, cfg, h, events...)
}
