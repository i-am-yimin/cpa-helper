package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"cpa-helper/backend/internal/platform/database"
	"github.com/google/uuid"
)

// Business observations are deliberately separate from the credential routing
// guard. This opt-in never starts probes, renews credentials or changes priority.
const businessAlertPrefix = "business:"

func businessAlertsEnabled() bool {
	return strings.EqualFold(notifyEnv("BUSINESS_ENABLED"), "true")
}

type businessSignal struct {
	scope, kind, message, recovery string
	active, known                  bool
}

func businessScope(rule string, target ...string) string {
	return businessAlertPrefix + rule + ":" + healthDigest(target...)
}

func (a *App) observeBusinessSignal(ctx context.Context, tx *database.Tx, s businessSignal) error {
	if !s.known {
		return nil // No data is not recovery.
	}
	var open int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM keeper_alerts WHERE scope=? AND kind<>'recovered' AND resolved_at=0", s.scope).Scan(&open); err != nil {
		return err
	}
	if s.active && open == 0 {
		return queueHealthAlert(ctx, tx, s.scope, uuid.NewString(), healthNotice{s.kind, s.message})
	}
	if !s.active && open > 0 {
		now := time.Now().UnixMilli()
		if _, err := tx.ExecContext(ctx, "UPDATE keeper_alerts SET resolved_at=? WHERE scope=? AND kind<>'recovered' AND resolved_at=0", now, s.scope); err != nil {
			return err
		}
		return queueHealthAlert(ctx, tx, s.scope, uuid.NewString(), healthNotice{"recovered", s.recovery})
	}
	return nil
}

// Use only stored, recent usage. Failure denominator includes failed requests;
// latency uses successful measured time-to-first-token, not long generation time.
type businessUsage struct{ total, failed, measured, slow int }

func usageBusinessSignals(scope string, u businessUsage) []businessSignal {
	fail := businessSignal{scope: businessScope("failure-rate", scope), kind: "failure", message: fmt.Sprintf("近 15 分钟请求失败 %d/%d（至少 5 次请求，失败率达到 20%%）。", u.failed, u.total), recovery: "请求失败率已恢复至 5% 或以下。"}
	if u.total >= 5 {
		fail.active = u.failed*100 >= u.total*20
		fail.known = fail.active || u.failed*100 <= u.total*5
	}
	lat := businessSignal{scope: businessScope("first-token-latency", scope), kind: "failure", message: fmt.Sprintf("近 15 分钟成功请求中，首 Token 耗时达到 10 秒的有 %d/%d 次。", u.slow, u.measured), recovery: "首 Token 延迟已恢复（慢请求比例不超过 10%）。"}
	if u.measured >= 10 {
		lat.active = u.slow*100 >= u.measured*25
		lat.known = lat.active || u.slow*100 <= u.measured*10
	}
	return []businessSignal{fail, lat}
}

func (a *App) businessUsageSignals(ctx context.Context, now time.Time) ([]businessSignal, error) {
	var u businessUsage
	err := a.db.QueryRowContext(ctx, `SELECT COUNT(*),
 COALESCE(SUM(CASE WHEN failed <> 0 THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN failed = 0 AND ttft_ms IS NOT NULL AND ttft_ms>0 THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN failed = 0 AND ttft_ms>=10000 THEN 1 ELSE 0 END),0)
 FROM usage_records WHERE timestamp>=? AND timestamp<?`, dbTime(now.Add(-15*time.Minute)), dbTime(now)).Scan(&u.total, &u.failed, &u.measured, &u.slow)
	if err != nil {
		return nil, err
	}
	signals := usageBusinessSignals("gateway", u)
	// Detect localized upstream problems that a healthy global average masks.
	// Suppress new provider-level faults while the corresponding gateway rule is
	// already active; preserve known recoveries for previously opened incidents.
	rows, err := a.db.QueryContext(ctx, `SELECT COALESCE(provider,''), COUNT(*),
 COALESCE(SUM(CASE WHEN failed <> 0 THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN failed = 0 AND ttft_ms IS NOT NULL AND ttft_ms>0 THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN failed = 0 AND ttft_ms>=10000 THEN 1 ELSE 0 END),0)
 FROM usage_records WHERE timestamp>=? AND timestamp<? GROUP BY COALESCE(provider,'') ORDER BY COUNT(*) DESC LIMIT 50`, dbTime(now.Add(-15*time.Minute)), dbTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var provider string
		var group businessUsage
		if err = rows.Scan(&provider, &group.total, &group.failed, &group.measured, &group.slow); err != nil {
			return nil, err
		}
		if provider == "" {
			continue
		}
		local := usageBusinessSignals("provider:"+provider, group)
		for i, s := range local {
			if signals[i].active && s.active {
				s.known = false
			}
			signals = append(signals, s)
		}
	}
	return signals, rows.Err()
}

func quotaBusinessSignals(name string, p *codexQuotaPolicy, now time.Time) []businessSignal {
	if p == nil || p.ManualDisabled || p.CheckedAt == nil || now.Sub(*p.CheckedAt) > 15*time.Minute || p.CheckedAt.After(now) {
		return nil
	}
	var out []businessSignal
	for _, w := range p.Observations {
		if (w.Window != "5h" && w.Window != "week") || w.Remaining < 0 || w.Remaining > 100 || (w.ResetAt != nil && !w.ResetAt.After(now)) {
			continue
		}
		s := businessSignal{scope: businessScope("quota-"+w.Window, name), kind: "failure", active: w.Remaining == 0, known: w.Remaining == 0 || w.Remaining >= 5, message: "凭证额度窗口已耗尽（剩余 0%）。", recovery: "凭证额度窗口已恢复，剩余不少于 5%。"}
		out = append(out, s)
	}
	return out
}

// Scheduled quality reports use the same fingerprint/ability verdict aggregation
// as the existing guard. Manual runs do not send alerts; uncertainty does not
// resolve an incident. Two distinct healthy scheduled reports are needed to clear.
type businessQualityReport struct {
	scope, model string
	report       qualityReport
	policy       qualityPolicy
	cycle        int64
}

func reportVerdict(r qualityReport, kind string) string {
	var rounds []qualitySample
	for _, s := range r.Samples {
		if s.Kind == kind {
			rounds = append(rounds, s)
		}
	}
	if len(rounds) == 0 {
		return "unknown"
	}
	return qualityOutcome(rounds)
}
func qualityBusinessSignals(reports []businessQualityReport) []businessSignal {
	var out []businessSignal
	if len(reports) > 0 {
		r := reports[0]
		bad, valid := false, false
		for _, s := range r.report.Samples {
			if s.Reason == "http_401" {
				bad = true
			}
			if s.Verdict == "ok" {
				valid = true
			}
		}
		out = append(out, businessSignal{scope: businessScope("credential-auth", r.scope, r.model), kind: "auth", message: "定时模型检查收到凭证 HTTP 401，可能需要重新授权。本告警未修改调度。", recovery: "后续定时检查通过，未出现凭证 HTTP 401。", active: bad, known: bad || valid})
	}
	for _, kind := range []string{"fingerprint", "ability"} {
		if len(reports) == 0 {
			continue
		}
		r := reports[0]
		if !slices.Contains(qualityKinds(r.policy), kind) {
			continue
		}
		v := reportVerdict(r.report, kind)
		s := businessSignal{scope: businessScope("quality-"+kind, r.scope, r.model), kind: "quality", message: "定时模型 " + kind + " 检查确认异常（至少两轮一致异常），本告警未修改调度。", recovery: "连续两次定时模型 " + kind + " 检查通过。", active: v == "degraded", known: v == "degraded"}
		if v == "healthy" && len(reports) > 1 && reportVerdict(reports[1].report, kind) == "healthy" {
			s.known = true
		}
		out = append(out, s)
	}
	return out
}

func (a *App) businessQualitySignals(ctx context.Context, now time.Time) ([]businessSignal, error) {
	// Only latest completed scheduled reports for current enabled settings.
	// Old reports from a disabled/reconfigured policy are not evidence.
	rows, err := a.db.QueryContext(ctx, `SELECT c.scope,c.model,c.cycle,c.report,h.settings
 FROM codex_checks c JOIN codex_health h ON h.scope=c.scope
 JOIN codex_quality_runs j ON j.scope=c.scope AND j.cycle=c.cycle
 WHERE c.finished_at>=? AND c.finished_at<=? AND c.cycle>0 AND j.source='scheduled' AND j.status IN ('healthy','observing','unknown','pending','degraded','failed')
 ORDER BY c.finished_at DESC,c.cycle DESC LIMIT 2000`, now.Add(-24*time.Hour).UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := map[string][]businessQualityReport{}
	for rows.Next() {
		var r businessQualityReport
		var report, policy string
		if err = rows.Scan(&r.scope, &r.model, &r.cycle, &report, &policy); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(report), &r.report) != nil || json.Unmarshal([]byte(policy), &r.policy) != nil || !r.policy.Enabled || r.report.Version != r.policy.Version || !slices.Contains(r.policy.Models, r.model) {
			continue
		}
		key := healthDigest(r.scope, r.model)
		if len(groups[key]) < 2 {
			groups[key] = append(groups[key], r)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	var out []businessSignal
	for _, g := range groups {
		out = append(out, qualityBusinessSignals(g)...)
	}
	return out, nil
}

func (a *App) businessAlertTick(ctx context.Context, cfg AppConfig) error {
	if !businessAlertsEnabled() {
		return nil
	}
	now := time.Now()
	signals, err := a.businessUsageSignals(ctx, now)
	if err != nil {
		return err
	}
	policies, _, err := a.batchCodexQuotaPolicies(ctx)
	if err != nil {
		return err
	}
	for name, p := range policies {
		signals = append(signals, quotaBusinessSignals(name, p, now)...)
	}
	// In enforcement mode the existing quality/auth guard owns those events.
	// Only in check-only mode evaluate quality results without mutating the guard.
	if cfg.CodexKeeper.DryRun {
		q, err := a.businessQualitySignals(ctx, now)
		if err != nil {
			return err
		}
		signals = append(signals, q...)
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, s := range signals {
		if err = a.observeBusinessSignal(ctx, tx, s); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Labels are looked up only for the authenticated alert center, never included
// in external notification payloads. Historical deleted targets remain masked.
func (a *App) businessAlertNames(ctx context.Context) (map[string]string, error) {
	names := map[string]string{}
	rows, err := a.db.QueryContext(ctx, "SELECT auth_name,scope,settings FROM codex_health")
	if err != nil {
		return names, err
	}
	for rows.Next() {
		var name, scope, raw string
		var p qualityPolicy
		if err = rows.Scan(&name, &scope, &raw); err != nil {
			rows.Close()
			return names, err
		}
		if json.Unmarshal([]byte(raw), &p) != nil {
			continue
		}
		for _, model := range p.Models {
			for _, rule := range []string{"quality-fingerprint", "quality-ability", "credential-auth"} {
				names[businessScope(rule, scope, model)] = name + " · " + model
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return names, err
	}
	rows, err = a.db.QueryContext(ctx, "SELECT auth_name FROM codex_quota_policies WHERE auth_name<>''")
	if err != nil {
		return names, err
	}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			rows.Close()
			return names, err
		}
		for _, rule := range []string{"quota-5h", "quota-week"} {
			names[businessScope(rule, name)] = name
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return names, err
	}
	rows, err = a.db.QueryContext(ctx, "SELECT DISTINCT COALESCE(provider,'') FROM usage_records WHERE timestamp>=? LIMIT 100", dbTime(time.Now().Add(-24*time.Hour)))
	if err != nil {
		return names, err
	}
	defer rows.Close()
	for rows.Next() {
		var provider string
		if err = rows.Scan(&provider); err != nil {
			return names, err
		}
		if provider == "" {
			continue
		}
		for _, rule := range []string{"failure-rate", "first-token-latency"} {
			names[businessScope(rule, "provider:"+provider)] = provider
		}
	}
	for _, rule := range []string{"failure-rate", "first-token-latency"} {
		names[businessScope(rule, "gateway")] = "CPA Gateway"
	}
	return names, rows.Err()
}
