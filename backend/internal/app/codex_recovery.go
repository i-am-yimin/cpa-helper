package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Login URLs and provider state are intentionally short-lived and never persisted.
type healthSession struct {
	ID, State, Target, Scope, Before, Metadata string
	Owner                                      int
	Base                                       *int
	OwnPause, WasDisabled                      bool
	Instance                                   string
	Until                                      time.Time
	Submitted                                  bool
}

func (a *App) targetLogin(w http.ResponseWriter, r *http.Request, user *AuthUser, cfg AppConfig, name string, tail []string) error {
	ctx := r.Context()
	unlock := a.lockCodexAuth(name)
	defer unlock()
	sess, ok := a.health.sessions.Load(name)
	if ok && !time.Now().Before(sess.(*healthSession).Until) {
		a.health.sessions.Delete(name)
		ok = false
	}
	if len(tail) == 0 {
		if err := requireMethod(r, http.MethodPost); err != nil {
			return err
		}
		if ok {
			return conflictError("该凭证正在等待授权，请完成或取消当前会话")
		}
		item, err := a.liveHealthTarget(ctx, cfg, name, "")
		if err != nil {
			return err
		}
		if _, ok := item["adopted"].(bool); !ok {
			return validationError("CPA 未提供原凭证加载状态，请检查 V8 定向授权支持")
		}
		if keeperBool(item["use_siwc"]) {
			return validationError("此授权模式尚不支持定向恢复")
		}
		index := healthIndex(item)
		target := keeperString(item["id"])
		var req struct {
			Index string `json:"auth_index"`
		}
		if err := decodeJSON(r, &req); err != nil || req.Index != index || target == "" {
			return conflictError("目标凭证已变化，请刷新列表后重试")
		}
		detail, err := a.getKeeperRemoteAuthFile(ctx, cfg, name)
		if err != nil || detail == nil {
			return validationError("无法核验原凭证")
		}
		if keeperFirstString(healthAccountID(item), healthAccountID(detail), item["email"], detail["email"]) == "" {
			return validationError("凭证缺少可核验的账号标识")
		}
		h, err := a.targetHealth(ctx, cfg, item)
		if err != nil {
			return err
		}
		p, err := a.getCodexQuotaPolicy(ctx, name)
		if err != nil {
			return err
		}
		h.capture(item, p)
		// A disabled file alone is never sufficient evidence that we own the pause.
		if prior, err := a.getKeeperState(ctx, name); err == nil && isKeeperRecoverableUnauthorizedDisabledState(prior) && !p.ManualDisabled && !p.Paused {
			var source string
			if a.db.QueryRowContext(ctx, "SELECT source FROM keeper_disabled_sources WHERE auth_name=? AND provider='codex'", name).Scan(&source) == nil && source == "automatic" {
				h.State.OwnPause = true
			}
		}
		q := url.Values{"name": {name}, "auth_index": {index}, "provider": {"codex"}, "is_webui": {"true"}, "verify": {"false"}}
		data, err := a.healthRequest(ctx, cfg, "GET", "oauth/auth-url", q, nil)
		if err != nil {
			return err
		}
		var start struct {
			URL, State string
			Target     string `json:"target_auth_id"`
		}
		if json.Unmarshal(data, &start) != nil || start.Target != target || validateKeeperOAuthState(start.State) != nil || validateKeeperOAuthURL(start.URL, "OAuth") != nil {
			return validationError("CPA 未绑定原凭证，请确认支持 V8 定向重授权")
		}
		u, _ := url.Parse(start.URL)
		if u.Scheme != "https" || u.User != nil || !strings.EqualFold(u.Host, "auth.openai.com") || u.Query().Get("state") != start.State || len(u.Query()["state"]) != 1 {
			return validationError("非预期的 Codex 授权地址")
		}
		s := &healthSession{ID: uuid.NewString(), State: start.State, Target: target, Scope: h.Scope, Owner: user.ID, Until: time.Now().Add(10 * time.Minute), Before: healthDigest(keeperString(detail["access_token"])), Metadata: routeMetadata(detail, item), Base: h.State.Base, OwnPause: h.State.OwnPause, WasDisabled: keeperBool(item["disabled"]), Instance: healthInstance(cfg)}
		a.health.sessions.Store(name, s)
		writeJSON(w, 200, map[string]any{"id": s.ID, "url": start.URL, "expires_at": s.Until.UnixMilli()})
		return nil
	}
	if !ok || len(tail) > 2 {
		return notFoundError("授权会话已过期，请重新发起")
	}
	s := sess.(*healthSession)
	if s.Owner != user.ID || s.ID != tail[0] || s.Instance != healthInstance(cfg) {
		return forbiddenError("授权会话不匹配")
	}
	q := url.Values{"state": {s.State}}
	if r.Method == http.MethodDelete && len(tail) == 1 {
		a.health.sessions.Delete(name)
		_, err := a.healthRequest(ctx, cfg, "DELETE", "oauth/session", q, nil)
		if err != nil {
			return err
		}
		writeJSON(w, 200, map[string]string{"status": "cancelled"})
		return nil
	}
	if len(tail) == 2 && tail[1] == "callback" && r.Method == http.MethodPost {
		var cb keeperOAuthCallbackRequest
		if err := decodeJSON(r, &cb); err != nil || validateKeeperOAuthURL(cb.RedirectURL, "URL") != nil {
			return validationError("回调地址无效")
		}
		parsed, err := url.Parse(cb.RedirectURL)
		if err != nil || s.Submitted || parsed.Query().Get("state") != s.State || parsed.Query().Get("code") == "" || len(parsed.Query()["state"]) != 1 || len(parsed.Query()["code"]) != 1 || parsed.User != nil || parsed.Query().Get("error") != "" {
			return conflictError("授权回调不匹配或已提交")
		}
		if _, err = a.liveHealthTarget(ctx, cfg, name, s.Scope); err != nil {
			return err
		}
		_, err = a.healthRequest(ctx, cfg, "POST", "oauth/callback", nil, map[string]string{"provider": "codex", "redirect_url": cb.RedirectURL})
		if err != nil {
			return err
		}
		s.Submitted = true
		writeJSON(w, 200, map[string]string{"status": "submitted"})
		return nil
	}
	if len(tail) != 1 || r.Method != http.MethodGet {
		return notFoundError("未找到操作")
	}
	data, err := a.healthRequest(ctx, cfg, "GET", "oauth/status", q, nil)
	if err != nil {
		return err
	}
	var status keeperOAuthStatusResponse
	if json.Unmarshal(data, &status) != nil {
		return validationError("无法读取授权结果")
	}
	reply := func(state string) error { writeJSON(w, 200, map[string]string{"status": state}); return nil }
	if status.Status == "wait" || status.Status == "pending" {
		return reply("waiting")
	}
	if status.Status != "ok" || status.AuthID != "" && status.AuthID != s.Target {
		a.health.sessions.Delete(name)
		return reply("failed")
	}
	item, err := a.liveHealthTarget(ctx, cfg, name, s.Scope)
	if err != nil {
		return err
	}
	if keeperString(item["id"]) != s.Target {
		return conflictError("原凭证已变化")
	}
	if _, ok := item["adopted"].(bool); !ok {
		return validationError("CPA 未返回运行时采纳状态，无法确认原凭证已加载")
	}
	if healthLoginRequired(item) || !keeperBool(item["adopted"]) {
		return reply("verifying")
	}
	detail, err := a.getKeeperRemoteAuthFile(ctx, cfg, name)
	if err != nil || detail == nil {
		return reply("verifying")
	}
	token := keeperString(detail["access_token"])
	if token == "" || s.Before == healthDigest(token) {
		return reply("verifying")
	}
	if routeMetadata(detail, item) != s.Metadata {
		return conflictError("代理、账号或路由属性发生变化，请核对后再启用")
	}
	h, err := a.targetHealth(ctx, cfg, item)
	if err != nil {
		return err
	}
	if !h.State.Saved {
		h.State.Base, h.State.Saved, h.State.OwnPause = s.Base, true, s.OwnPause
	}
	item["account_id"] = healthAccountID(detail)
	result := a.checkKeeperUsage(ctx, cfg, item)
	if !healthOK(result) {
		return reply("verifying")
	}
	p, err := a.getCodexQuotaPolicy(ctx, name)
	if err != nil {
		return err
	}
	if s.WasDisabled && !h.State.OwnPause && !p.Paused && !p.ManualDisabled && !keeperBool(item["disabled"]) {
		// Core must not silently remove a pre-existing external pause.
		if err = a.setKeeperRemoteDisabled(ctx, cfg, name, true); err != nil {
			return conflictError("原停用状态未确认")
		}
		item["disabled"] = true
	}
	if h.State.OwnPause {
		p.CredentialBlocked = true
	}
	if err = a.observeCodexQuota(ctx, cfg, name, p, item, parseKeeperUsageInfo(result.JSONData)); err != nil {
		return err
	}
	h.State.Auth = "verified"
	// The operator explicitly authorized this session; automatic tasks remain in dry-run.
	cfg.CodexKeeper.DryRun = false
	if err = a.reconcileHealth(ctx, cfg, h); err != nil {
		return err
	}
	a.health.sessions.Delete(name)
	return reply("ok")
}
func routeMetadata(detail, item map[string]any) string {
	fields := []any{strings.ToLower(keeperString(detail["email"])), healthAccountID(detail)}
	for _, key := range []string{"proxy_url", "prefix", "note", "groups", "group", "group_ids", "tags", "label", "weight", "headers"} {
		fields = append(fields, detail[key], item[key])
	}
	data, _ := json.Marshal(fields)
	return healthDigest(string(data))
}
func healthOK(r keeperHTTPResult) bool {
	return r.StatusCode != nil && *r.StatusCode >= 200 && *r.StatusCode < 300 && r.JSONData != nil && !isBadKeeperCredential(r)
}

// Called under lockCodexAuth. A generic refresh failure is not a terminal grant rejection.
func (a *App) recoverUnauthorized(ctx context.Context, cfg AppConfig, name, index string, probe bool) (keeperHTTPResult, error) {
	var out keeperHTTPResult
	if cfg.CodexKeeper.DryRun {
		return out, nil
	}
	item, err := a.liveHealthTarget(ctx, cfg, name, "")
	if err != nil {
		return out, err
	}
	if index != "" && healthIndex(item) != index {
		return out, conflictError("已忽略旧凭证事件")
	}
	h, err := a.targetHealth(ctx, cfg, item)
	if err != nil {
		return out, err
	}
	if healthLoginRequired(item) || h.State.Auth == "required" {
		if h.State.Auth == "required" && h.Pending == 0 && keeperBool(item["disabled"]) {
			return out, nil
		}
		return out, a.requireLogin(ctx, cfg, h)
	}
	if h.State.Auth != "" || keeperBool(item["disabled"]) || keeperString(item["renewal_state"]) == "retry_scheduled" {
		return out, nil
	}
	if _, ok := a.health.sessions.Load(name); ok {
		return out, nil
	}
	if probe {
		out = a.checkKeeperUsage(ctx, cfg, item)
		if out.StatusCode == nil {
			if out.ManagementUnauthorized {
				return out, errHealthManagementAuth
			}
			return out, errors.New("usage unavailable")
		}
		if *out.StatusCode != 401 || isKeeperTransientWarning(out) {
			return out, nil
		}
	}
	if time.Now().UnixMilli()-h.State.LastRefresh < 300000 {
		return out, errors.New("refresh already attempted")
	}
	h.State.LastRefresh = time.Now().UnixMilli()
	if err = a.saveHealth(ctx, h); err != nil {
		return out, err
	}
	_, refreshErr := a.healthRequest(ctx, cfg, "POST", "credentials/refresh", nil, map[string]string{"name": name, "auth_index": healthIndex(item)})
	item, err = a.liveHealthTarget(ctx, cfg, name, h.Scope)
	if err != nil {
		return out, err
	}
	if healthLoginRequired(item) {
		return out, a.requireLogin(ctx, cfg, h)
	}
	if errors.Is(refreshErr, errHealthManagementAuth) {
		return out, refreshErr
	}
	out = a.checkKeeperUsage(ctx, cfg, item)
	if refreshErr != nil && !healthOK(out) {
		// A missing refresh endpoint must not trigger the pre-V8 legacy
		// fallback after the credential list already identified a V8 Core.
		return out, errors.New("refresh unavailable")
	}
	if !healthOK(out) {
		return out, errors.New("refresh unconfirmed")
	}
	return out, nil
}

func (a *App) healthAPI(w http.ResponseWriter, r *http.Request, user *AuthUser, parts []string) error {
	ctx := r.Context()
	cfg, err := a.loadConfig(ctx)
	if err != nil {
		return err
	}
	if parts[0] == "health" {
		if err := requireMethod(r, "GET"); err != nil {
			return err
		}
		var unread int
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM keeper_alerts a JOIN keeper_deliveries d ON d.alert_id=a.id WHERE a.ack_at=0 AND a.resolved_at=0 AND d.channel='inbox'`).Scan(&unread); err != nil {
			return err
		}
		items, err := a.qualityAccounts(ctx)
		if err != nil {
			return err
		}
		_, vaultConfigured := loginVaultKey()
		boundCredentials, err := a.boundCodexLoginCredentials(ctx)
		if err != nil {
			return err
		}
		writeJSON(w, 200, map[string]any{
			"accounts":          items,
			"unread":            unread,
			"dry_run":           cfg.CodexKeeper.DryRun,
			"collector":         cfg.Collector.Enabled,
			"defaults":          defaultQualityPolicy(),
			"vault_configured":  vaultConfigured,
			"login_credentials": boundCredentials,
		})
		return nil
	}
	name, err := keeperAccountNameFromPath(parts[1])
	if err != nil {
		return err
	}
	if parts[2] == "reauthorize" {
		return a.targetLogin(w, r, user, cfg, name, parts[3:])
	}
	if len(parts) != 3 {
		return notFoundError("未找到操作")
	}
	unlock := a.lockCodexAuth(name)
	defer unlock()
	item, err := a.liveHealthTarget(ctx, cfg, name, "")
	if err != nil {
		return err
	}
	h, err := a.targetHealth(ctx, cfg, item)
	if err != nil {
		return err
	}
	if parts[2] == "quality-runs" {
		switch r.Method {
		case http.MethodPost:
			return a.runManualQuality(w, r, cfg, h, item)
		case http.MethodGet:
			return a.qualityHistory(w, r, h.Scope)
		default:
			return methodNotAllowed()
		}
	}
	if r.Method == "GET" {
		h.Blocked, err = a.qualityGuard(ctx, h, item)
		if err != nil {
			return err
		}
		if err = a.attachQualityRuns(ctx, map[string]*codexHealth{name: h}, h.Scope); err != nil {
			return err
		}
		writeJSON(w, 200, h)
		return nil
	}
	if err = requireMethod(r, "PUT"); err != nil {
		return err
	}
	p := defaultQualityPolicy()
	if decodeJSON(r, &p) != nil {
		return validationError("无效的巡检配置")
	}
	if p.Version != h.Policy.Version {
		return conflictError("配置已变化，请刷新后再试")
	}
	if err = p.validate(); err != nil {
		return err
	}
	if p.Enabled {
		if keeperBool(item["use_siwc"]) {
			return validationError("此授权模式不支持定向巡检")
		}
		available, e := a.availableQualityModels(ctx, cfg, name)
		if e != nil {
			return e
		}
		for _, m := range p.Models {
			if !available[m] {
				return validationError("所选模型不在凭证的可用列表中")
			}
		}
	}
	priorLimited := h.State.restricted()
	kept := map[string]healthIncident{}
	if p.Enabled {
		for _, model := range p.Models {
			for _, kind := range qualityKinds(p) {
				key := model + "/" + kind
				if old, ok := h.State.Incidents[key]; ok {
					if kind == "ability" && (p.Pass != h.Policy.Pass || p.Drop != h.Policy.Drop) {
						old.History = nil
						old.Streak = 0
					}
					if kind == "fingerprint" && p.Confidence != h.Policy.Confidence {
						old.Streak = 0
					}
					kept[key] = old
				}
			}
		}
	}
	h.State.Incidents = kept
	p.Version++
	h.Policy = p
	h.Next = 0
	if p.Enabled {
		h.Next = time.Now().Add(time.Duration(p.Minutes) * time.Minute).UnixMilli()
	}
	if priorLimited {
		if cfg.CodexKeeper.DryRun {
			return conflictError("当前处于模拟模式，无法更改正在生效的降权策略")
		}
		err = a.reconcileHealth(ctx, cfg, h)
	} else {
		err = a.saveHealth(ctx, h)
	}
	if err != nil {
		return err
	}
	writeJSON(w, 200, h)
	return nil
}
