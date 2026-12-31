package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// Each job owns one or more per-model reports. Positive cycles are scheduled
// slots (milliseconds); negative cycles are independent manual executions.
type qualityRun struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Started  int64  `json:"started"`
	Finished int64  `json:"finished"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	Calls    int    `json:"calls"`
}

func nextQualitySlot(due int64, minutes int, now int64) int64 {
	if due > now {
		return due
	}
	period := int64(minutes) * 60000
	return due + ((now-due)/period+1)*period
}

// The migration marks old policies but cannot know when the new server will
// start. Clear the marker atomically, before the first scheduler tick.
func (a *App) prepareQuality(ctx context.Context, at time.Time) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := at.UnixMilli()
	_, err = tx.ExecContext(ctx, `UPDATE codex_quality_runs SET status='interrupted',finished_at=?,
 calls=(SELECT COALESCE(SUM(c.calls),0) FROM codex_checks c WHERE c.scope=codex_quality_runs.scope AND c.cycle=codex_quality_runs.cycle)
 WHERE status='running'`, now)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+healthCols+" FROM codex_health WHERE advance_on_start=1")
	if err != nil {
		return err
	}
	defer rows.Close()
	var old []*codexHealth
	for rows.Next() {
		h, e := scanHealth(rows)
		if e != nil {
			return e
		}
		old = append(old, h)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, h := range old {
		if h.Policy.Enabled && h.Next > 0 && h.Next < now {
			if err = h.Policy.validate(); err != nil {
				return err
			}
			// A slot exactly at startup is still due.
			h.Next = nextQualitySlot(h.Next, h.Policy.Minutes, now-1)
		}
		if _, err = tx.ExecContext(ctx, "UPDATE codex_health SET next_due=?, advance_on_start=0 WHERE auth_name=?", h.Next, h.Name); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (a *App) qualityBlock(h *codexHealth, p *codexQuotaPolicy, cooldown bool) string {
	if _, waiting := a.health.sessions.Load(h.Name); waiting {
		return "authorizing"
	}
	switch {
	case h.State.Auth != "":
		return "authorization"
	case h.Pending != 0 || h.State.SyncError != "":
		return "sync_pending"
	case p.ManualDisabled:
		return "disabled"
	case p.CredentialBlocked:
		return "credential"
	case p.Paused:
		return "quota"
	case cooldown:
		return "cooldown"
	}
	return ""
}

func (a *App) qualityGuard(ctx context.Context, h *codexHealth, item map[string]any) (string, error) {
	p, err := a.getCodexQuotaPolicy(ctx, h.Name)
	if err != nil {
		return "", err
	}
	cd, err := a.getKeeperCooldown(ctx, h.Name)
	if err != nil {
		return "", err
	}
	if reason := a.qualityBlock(h, p, cd != nil); reason != "" {
		return reason, nil
	}
	switch {
	case healthLoginRequired(item):
		return "authorization", nil
	case keeperBool(item["disabled"]):
		return "disabled", nil
	case keeperBool(item["use_siwc"]):
		return "unsupported", nil
	}
	return "", nil
}

const runFields = "id,source,started_at,finished_at,status,reason,calls"

func (r *qualityRun) fields() []any {
	return []any{&r.ID, &r.Source, &r.Started, &r.Finished, &r.Status, &r.Reason, &r.Calls}
}

// The newest attempt may have been skipped. Keep the last actual model check
// independently, including while its successor is running.
func (a *App) attachQualityRuns(ctx context.Context, items map[string]*codexHealth, scope string) error {
	// Index lookups keep dashboard refreshes independent of history size.
	targets := `SELECT scope FROM codex_health UNION ALL
 SELECT scope FROM codex_quality_runs WHERE status='running' AND source='manual'`
	var args []any
	if scope != "" {
		targets = "SELECT CAST(? AS TEXT) AS scope"
		args = append(args, scope)
	}
	rows, err := a.db.QueryContext(ctx, `WITH targets AS (`+targets+`)
 SELECT auth_name,scope,`+runFields+` FROM codex_quality_runs WHERE id IN (
   SELECT (SELECT id FROM codex_quality_runs r WHERE r.scope=t.scope ORDER BY started_at DESC,cycle DESC LIMIT 1) FROM targets t
   UNION ALL
   SELECT (SELECT id FROM codex_quality_runs r WHERE r.scope=t.scope AND calls>0 AND status<>'running'
           ORDER BY started_at DESC,cycle DESC LIMIT 1) FROM targets t
 ) ORDER BY started_at DESC,cycle DESC`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, s string
		var run qualityRun
		if err = rows.Scan(append([]any{&name, &s}, run.fields()...)...); err != nil {
			return err
		}
		h := items[name]
		// A manual run can precede the first policy save. Show it on the
		// dashboard without creating a policy or retaining a stale identity.
		if h == nil && run.Status == "running" && run.Source == "manual" {
			h = &codexHealth{Name: name, Scope: s, Policy: defaultQualityPolicy(), State: guardState{Incidents: map[string]healthIncident{}}}
			items[name] = h
		}
		if h == nil || h.Scope != s {
			continue
		}
		if h.Latest == nil {
			h.Latest = &run
		}
		if run.Calls > 0 && run.Status != "running" {
			h.LastCheck = &run
		}
	}
	return rows.Err()
}

func (a *App) availableQualityModels(ctx context.Context, cfg AppConfig, name string) (map[string]bool, error) {
	items, err := a.listKeeperRemoteAuthFileModels(ctx, cfg, name)
	if err != nil {
		return nil, err
	}
	models := make(map[string]bool, len(items))
	for _, m := range items {
		models[keeperString(m["id"])] = true
	}
	return models, nil
}

type qualityJob struct {
	run     qualityRun
	h       *codexHealth
	cycle   int64
	models  map[string]bool
	observe bool
}

// The active-job index is shared by both entry points. Do not advance a
// scheduled slot when a manual job owns the credential.
func (a *App) reserveQuality(ctx context.Context, j *qualityJob) (bool, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	r, h := j.run, j.h
	result, err := tx.ExecContext(ctx, `INSERT INTO codex_quality_runs(id,scope,auth_name,cycle,source,started_at,status)
 VALUES(?,?,?,?,?,?,'running') ON CONFLICT DO NOTHING`, r.ID, h.Scope, h.Name, j.cycle, r.Source, r.Started)
	if err != nil {
		return false, err
	}
	if n, e := result.RowsAffected(); e != nil || n == 0 {
		return false, e
	}
	if r.Source == "scheduled" {
		h.Next = nextQualitySlot(j.cycle, h.Policy.Minutes, r.Started)
		result, err = tx.ExecContext(ctx, "UPDATE codex_health SET next_due=? WHERE auth_name=? AND scope=? AND next_due=?", h.Next, h.Name, h.Scope, j.cycle)
		if err != nil {
			return false, err
		}
		if n, e := result.RowsAffected(); e != nil || n == 0 {
			return false, e
		}
	}
	return true, tx.Commit()
}

func (a *App) runManualQuality(w http.ResponseWriter, r *http.Request, cfg AppConfig, h *codexHealth, item map[string]any) error {
	ctx := r.Context()
	var req struct {
		RequestID string        `json:"request_id"`
		Scope     string        `json:"scope"`
		Policy    qualityPolicy `json:"policy"`
	}
	if decodeJSON(r, &req) != nil || uuid.Validate(req.RequestID) != nil {
		return validationError("无效的检测请求标识")
	}
	if req.Scope != h.Scope {
		return conflictError("凭证身份已变化，请重新打开巡检设置")
	}
	p := req.Policy
	p.Enabled = true
	p.Minutes, p.RetryMinutes, p.Cap, p.Version = h.Policy.Minutes, h.Policy.RetryMinutes, h.Policy.Cap, h.Policy.Version
	if err := p.validate(); err != nil {
		return err
	}
	id := healthDigest(h.Scope, req.RequestID)
	var prior qualityRun
	err := a.db.QueryRowContext(ctx, "SELECT "+runFields+" FROM codex_quality_runs WHERE id=?", id).Scan(prior.fields()...)
	if err == nil {
		writeJSON(w, http.StatusOK, prior)
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if reason, e := a.qualityGuard(ctx, h, item); e != nil {
		return e
	} else if reason != "" {
		return conflictError("凭证当前无法检测，请检查授权、暂停或冷却状态")
	}
	models, err := a.availableQualityModels(ctx, cfg, h.Name)
	if err != nil {
		return err
	}
	for _, m := range p.Models {
		if !models[m] {
			return validationError("所选模型不在凭证的可用列表中")
		}
	}
	h.Policy = p // request-local snapshot, never saved
	now := time.Now()
	job := &qualityJob{h: h, cycle: -now.UnixMicro(), models: models, observe: true,
		run: qualityRun{ID: id, Source: "manual", Status: "running", Started: now.UnixMilli()}}
	accepted := job.run
	if err = a.startManualQuality(ctx, cfg, job); err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, accepted)
	return nil
}

func (a *App) startManualQuality(ctx context.Context, cfg AppConfig, job *qualityJob) error {
	a.health.mu.Lock()
	defer a.health.mu.Unlock()
	if a.health.ctx.Err() != nil {
		return conflictError("服务正在停止")
	}
	reserved, err := a.reserveQuality(ctx, job)
	if err != nil {
		return err
	}
	if !reserved {
		return conflictError("此凭证已有检测正在执行")
	}
	a.health.wg.Add(1)
	go func() {
		defer a.health.wg.Done()
		if e := a.executeQuality(a.health.ctx, cfg, job); e != nil {
			log.Print("codex health: manual quality check incomplete")
		}
	}()
	return nil
}

// A terminal state is persisted even if a stop signal cancelled the probe.
func (a *App) finishQuality(ctx context.Context, j *qualityJob, runErr error) error {
	r := &j.run
	if ctx.Err() != nil {
		r.Status = "interrupted"
	} else if runErr != nil {
		r.Status = "failed"
	} else if r.Status == "running" {
		r.Status = "healthy"
	}
	finishedAt := time.Now().UnixMilli()
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := a.db.ExecContext(cleanup, `UPDATE codex_quality_runs SET status=?,reason=?,finished_at=?,
 calls=(SELECT COALESCE(SUM(calls),0) FROM codex_checks WHERE scope=? AND cycle=?) WHERE id=?`,
		r.Status, r.Reason, finishedAt, j.h.Scope, j.cycle, r.ID)
	if err == nil && j.run.Source == "scheduled" && j.h != nil && j.h.Policy.Enabled && j.h.Policy.RetryMinutes > 0 && qualityShouldRetry(r.Status, r.Reason) {
		streak := 1
		rows, qErr := a.db.QueryContext(cleanup, `SELECT status FROM codex_quality_runs
 WHERE scope=? AND source='scheduled' AND status NOT IN ('running','skipped')
 ORDER BY started_at DESC, cycle DESC LIMIT 10`, j.h.Scope)
		if qErr == nil {
			streak = 0
			for rows.Next() {
				var st string
				if sErr := rows.Scan(&st); sErr != nil {
					break
				}
				if st == "healthy" {
					break
				}
				streak++
			}
			rows.Close()
			if streak < 1 {
				streak = 1
			}
		}
		if delay := qualityRetryDelay(j.h.Policy, r.Status, streak); delay > 0 {
			retryAt := finishedAt + delay.Milliseconds()
			if j.h.Next <= 0 || retryAt < j.h.Next {
				if res, uErr := a.db.ExecContext(cleanup, `UPDATE codex_health SET next_due=? WHERE auth_name=? AND scope=? AND next_due=?`,
					retryAt, j.h.Name, j.h.Scope, j.h.Next); uErr == nil {
					if n, _ := res.RowsAffected(); n == 1 {
						j.h.Next = retryAt
					}
				}
			}
		}
	}
	return errors.Join(runErr, err)
}

func qualityShouldRetry(status, reason string) bool {
	switch status {
	case "observing", "degraded", "pending", "interrupted":
		return true
	case "unknown":
		return reason != "unsupported" && reason != "model_unavailable"
	case "failed":
		return reason != "stopped" && reason != "unavailable" && reason != "management_401"
	default:
		return false
	}
}

func qualityRetryDelay(p qualityPolicy, status string, streak int) time.Duration {
	if p.RetryMinutes <= 0 || p.Minutes <= 0 {
		return 0
	}
	base := min(p.RetryMinutes, p.Minutes)
	if status == "observing" || status == "interrupted" || streak <= 1 {
		return time.Duration(base) * time.Minute
	}
	maxCap := min(max(base, 120), p.Minutes)
	delay := base
	for i := 1; i < streak && delay < maxCap; i++ {
		delay *= 2
	}
	delay = min(delay, maxCap)
	return time.Duration(delay) * time.Minute
}

func (r *qualityRun) include(report *qualityReport) {
	// A job may cover multiple checks and models. Aggregate deterministically
	// without turning a pending review into a confirmed degradation.
	severity := map[string]int{"healthy": 1, "observing": 2, "unknown": 3, "pending": 4, "degraded": 5}
	for _, result := range report.Outcome {
		if severity[result] > severity[r.Status] {
			r.Status = result
		}
	}
	if report.Calls == 0 && severity[r.Status] < severity["unknown"] {
		r.Status = "unknown"
	}
	if report.Reason != "" {
		r.Reason = report.Reason
	} else if r.Status == "degraded" || r.Status == "healthy" {
		r.Reason = ""
	} else {
		for _, s := range report.Samples {
			if s.Reason != "" {
				r.Reason = s.Reason
			}
		}
	}
}

func (a *App) qualityAccounts(ctx context.Context) (map[string]*codexHealth, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT h.auth_name,h.scope,h.settings,h.state_json,h.next_due,h.pending,
 COALESCE(q.policy_json,'{}'),CASE WHEN c.auth_name IS NULL THEN 0 ELSE 1 END
 FROM codex_health h LEFT JOIN codex_quota_policies q ON q.auth_name=h.auth_name
 LEFT JOIN codex_keeper_cooldowns c ON c.auth_name=h.auth_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := map[string]*codexHealth{}
	for rows.Next() {
		var raw string
		var cooldown int
		h, e := scanHealth(rows, &raw, &cooldown)
		if e != nil {
			return nil, e
		}
		var policy codexQuotaPolicy
		if e = json.Unmarshal([]byte(raw), &policy); e != nil {
			return nil, e
		}
		h.Blocked = a.qualityBlock(h, &policy, cooldown != 0)
		items[h.Name] = h
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return items, a.attachQualityRuns(ctx, items, "")
}
