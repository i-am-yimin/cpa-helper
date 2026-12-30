package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"
)

func (a *App) startHealth(ctx context.Context) {
	loop := func(delay time.Duration, allowDryRun bool, fn func(context.Context, AppConfig) error) {
		a.health.wg.Add(1)
		go func() {
			defer a.health.wg.Done()
			timer := time.NewTicker(delay)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
				cfg, err := a.loadConfig(ctx)
				if delay == time.Minute {
					a.health.sessions.Range(func(k, v any) bool {
						if time.Now().After(v.(*healthSession).Until) {
							a.health.sessions.CompareAndDelete(k, v)
						}
						return true
					})
				}
				if err == nil && (allowDryRun || !cfg.CodexKeeper.DryRun) {
					err = fn(ctx, cfg)
				}
				if err != nil && ctx.Err() == nil {
					log.Print("codex health: background check incomplete")
				}
			}
		}()
	}
	loop(3*time.Second, false, a.renewHealth)
	loop(10*time.Second, true, a.qualityTick)
	loop(5*time.Second, true, a.deliverHealth)
	loop(60*time.Second, true, a.businessAlertTick)
	loop(time.Minute, false, a.repairHealth)
}
func (a *App) enqueueHealthRenewal(ctx context.Context, cfg AppConfig, name, idx, key string, at time.Time) error {
	if cfg.CodexKeeper.DryRun || idx == "" && name == "" {
		return nil
	}
	now := time.Now().UnixMilli()
	_, err := a.db.ExecContext(ctx, `INSERT INTO codex_renewals(event_key,instance,auth_name,auth_index,occurred_at,retry_at) VALUES(?,?,?,?,?,?) ON CONFLICT(event_key) DO NOTHING`, key, healthInstance(cfg), name, idx, at.UnixMilli(), now)
	return err
}
func (a *App) renewHealth(ctx context.Context, cfg AppConfig) error {
	now := time.Now().UnixMilli()
	rows, err := a.db.QueryContext(ctx, "SELECT event_key,instance,auth_name,auth_index,attempts,occurred_at FROM codex_renewals WHERE retry_at<=? ORDER BY retry_at LIMIT 100", now)
	if err != nil {
		return err
	}
	type entry struct {
		key, instance, name, index string
		attempt                    int
		at                         int64
	}
	var batch []entry
	for rows.Next() {
		var e entry
		if err = rows.Scan(&e.key, &e.instance, &e.name, &e.index, &e.attempt, &e.at); err != nil {
			rows.Close()
			return err
		}
		batch = append(batch, e)
	}
	rows.Close()
	if err = rows.Err(); err != nil || len(batch) == 0 {
		return err
	}
	files, readErr := a.healthCredentials(ctx, cfg)
	done := map[string]error{}
	for _, e := range batch {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var failure error
		scope := healthDigest(e.instance, e.name, e.index)
		if e.instance == healthInstance(cfg) && now-e.at < 3600000 {
			item, resolveErr := healthTarget(files, e.name, e.index)
			if readErr != nil {
				failure = readErr
			} else if resolveErr == nil {
				name := keeperString(item["name"])
				scope = healthScope(cfg, item)
				if prev, ok := done[name]; ok {
					failure = prev
				} else {
					unlock := a.lockCodexAuth(name)
					_, failure = a.recoverUnauthorized(ctx, cfg, name, healthIndex(item), true)
					unlock()
					done[name] = failure
				}
			}
		}
		if failure != nil && e.attempt < 2 {
			_, err = a.db.ExecContext(ctx, "UPDATE codex_renewals SET attempts=attempts+1,retry_at=? WHERE event_key=?", now+int64(60000*(e.attempt+1)), e.key)
		} else {
			if failure != nil {
				message := "无法确认凭证续期状态，请检查 Core 的 V8 接口"
				if errors.Is(failure, errHealthManagementAuth) {
					scope = e.instance
					message = "管理认证失败，请检查 CPA 管理密钥"
				}
				if err = a.serviceNotice(ctx, scope, "renewal", message); err != nil {
					return err
				}
			}
			_, err = a.db.ExecContext(ctx, "DELETE FROM codex_renewals WHERE event_key=?", e.key)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
func (a *App) dueHealth(ctx context.Context, repair bool) ([]string, error) {
	field := "next_due"
	if repair {
		field = "pending"
	}
	rows, err := a.db.QueryContext(ctx, "SELECT auth_name FROM codex_health WHERE "+field+">0 AND "+field+"<=? ORDER BY "+field+" LIMIT 64", time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}
func (a *App) repairHealth(ctx context.Context, cfg AppConfig) error {
	names, err := a.dueHealth(ctx, true)
	if err != nil {
		return err
	}
	for _, name := range names {
		unlock := a.lockCodexAuth(name)
		h, e := a.storedHealth(ctx, name)
		if e == nil && h != nil && h.Pending > 0 {
			_ = a.reconcileHealth(ctx, cfg, h)
		}
		unlock()
	}
	return nil
}
func (a *App) qualityTick(ctx context.Context, cfg AppConfig) error {
	names, err := a.dueHealth(ctx, false)
	if err != nil {
		return err
	}
	group := new(errgroup.Group)
	group.SetLimit(max(1, min(4, cfg.CodexKeeper.WorkerThreads)))
	for _, name := range names {
		if ctx.Err() != nil {
			break
		}
		group.Go(func() error { return a.qualityCycle(ctx, cfg, name) })
	}
	return group.Wait()
}
func (a *App) qualityCycle(ctx context.Context, cfg AppConfig, name string) error {
	unlock := a.lockCodexAuth(name)
	h, err := a.storedHealth(ctx, name)
	now := time.Now().UnixMilli()
	if err != nil || h == nil || !h.Policy.Enabled || h.Next <= 0 || h.Next > now {
		unlock()
		return err
	}
	if err = h.Policy.validate(); err != nil {
		unlock()
		return err
	}
	j := &qualityJob{h: h, cycle: h.Next, observe: cfg.CodexKeeper.DryRun, run: qualityRun{
		ID: healthDigest(h.Scope, "scheduled", strconv.FormatInt(h.Next, 10)), Source: "scheduled", Started: now, Status: "running"}}
	ok, err := a.reserveQuality(ctx, j)
	unlock()
	if err != nil || !ok {
		return err
	}
	return a.executeQuality(ctx, cfg, j)
}

// Recheck after remote I/O. A skipped diagnostic must not enqueue a delayed
// notification or trigger a credential change.
func (a *App) skipQuality(ctx context.Context, cfg AppConfig, j *qualityJob, reason string) error {
	j.run.Status, j.run.Reason = "skipped", reason
	if j.observe || (reason != "target" && reason != "models" && reason != "authorization") {
		return nil
	}
	unlock := a.lockCodexAuth(j.h.Name)
	defer unlock()
	current, err := a.loadConfig(ctx)
	if err != nil || current.CodexKeeper.DryRun || healthInstance(current) != healthInstance(cfg) {
		return err
	}
	h, err := a.storedHealth(ctx, j.h.Name)
	if err != nil || h == nil || h.Scope != j.h.Scope || h.Policy.Version != j.h.Policy.Version {
		return err
	}
	switch reason {
	case "authorization":
		if h.State.Auth == "" {
			return a.requireLogin(ctx, current, h)
		}
	case "target":
		return a.serviceNotice(ctx, h.Scope, "target", "无法唯一定位 Codex 凭证，已跳过检测")
	case "models":
		return a.serviceNotice(ctx, h.Scope, "models", "无法核对当前凭证的模型列表，已跳过检测")
	}
	return nil
}

func (a *App) executeQuality(ctx context.Context, cfg AppConfig, j *qualityJob) (runErr error) {
	defer func() { runErr = a.finishQuality(ctx, j, runErr) }()
	h, cycle := j.h, j.cycle
	if j.run.Source == "scheduled" {
		item, err := a.liveHealthTarget(ctx, cfg, h.Name, h.Scope)
		if err != nil {
			return a.skipQuality(ctx, cfg, j, "target")
		}
		reason, err := a.qualityGuard(ctx, h, item)
		if err != nil {
			return err
		}
		if reason != "" {
			return a.skipQuality(ctx, cfg, j, reason)
		}
		j.models, err = a.availableQualityModels(ctx, cfg, h.Name)
		if err != nil {
			return a.skipQuality(ctx, cfg, j, "models")
		}
	}
	var failures error
	models := j.models
	for _, m := range h.Policy.Models {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		report := &qualityReport{Model: m, Version: h.Policy.Version, Started: time.Now().UnixMilli(), Outcome: map[string]string{}, Samples: []qualitySample{}}
		q := &qualityProbe{app: a, h: h, cfg: cfg, cycle: cycle, report: report, job: j}
		r, e := a.db.ExecContext(ctx, `INSERT INTO codex_checks(scope,model,cycle,started_at) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, h.Scope, m, cycle, report.Started)
		if e != nil {
			return e
		}
		if n, _ := r.RowsAffected(); n == 0 {
			continue
		}
		for _, kind := range qualityKinds(h.Policy) {
			if !models[m] {
				missing := qualitySample{Round: 1, Kind: kind, Verdict: "unknown", Reason: "model_unavailable"}
				report.Samples = append(report.Samples, missing)
				report.Outcome[kind] = "unknown"
				key := m + "/" + kind
				if e = q.record(ctx, key, h.State.Incidents[key], "unknown", []qualitySample{missing}); e != nil {
					failures = errors.Join(failures, e)
				}
				continue
			}
			if e = q.inspect(ctx, kind); e != nil {
				report.Reason = "sync_failed"
				failures = errors.Join(failures, e)
			}
			if len(report.Samples) > 0 {
				switch report.Samples[len(report.Samples)-1].Reason {
				case "http_401", "management_401", "stopped", "unavailable":
					j.run.Status = "failed"
					j.run.Reason = report.Samples[len(report.Samples)-1].Reason
					report.Finished = time.Now().UnixMilli()
					return errors.Join(failures, q.persist(ctx))
				}
			}
		}
		report.Finished = time.Now().UnixMilli()
		j.run.include(report)
		if e = q.persist(ctx); e != nil {
			return e
		}
	}
	return failures
}
func (q *qualityProbe) persist(ctx context.Context) error {
	data, err := json.Marshal(q.report)
	if err != nil {
		return err
	}
	_, err = q.app.db.ExecContext(ctx, "UPDATE codex_checks SET report=?,finished_at=? WHERE scope=? AND model=? AND cycle=?", string(data), q.report.Finished, q.h.Scope, q.report.Model, q.cycle)
	return err
}
func (q *qualityProbe) inspect(ctx context.Context, kind string) error {
	key := q.report.Model + "/" + kind
	prior := q.h.State.Incidents[key]
	rounds := []qualitySample{}
	for round := 1; round <= 3; round++ {
		calls, tokens := q.report.Calls, q.report.Tokens
		s := q.sample(ctx, kind, round, prior)
		s.Calls, s.Tokens = q.report.Calls-calls, q.report.Tokens-tokens
		rounds = append(rounds, s)
		q.report.Samples = append(q.report.Samples, s)
		if err := q.persist(ctx); err != nil {
			return err
		}
		if s.Reason == "stopped" {
			return nil
		}
		if round == 1 {
			if s.Verdict != "bad" {
				break
			}
			if err := q.record(ctx, key, prior, "checking", rounds); err != nil {
				if q.app.healthBlocks(ctx, q.h.Name) {
					return err
				}
				q.report.Reason = "sync_failed"
			}
		}
		if s.Reason == "http_401" || s.Reason == "management_401" {
			break
		}
	}
	outcome := qualityOutcome(rounds)
	q.report.Outcome[kind] = outcome
	return q.record(ctx, key, prior, outcome, rounds)
}
func (q *qualityProbe) record(ctx context.Context, key string, prior healthIncident, outcome string, rounds []qualitySample) error {
	if q.job != nil && q.job.observe {
		return nil
	}
	a := q.app
	unlock := a.lockCodexAuth(q.h.Name)
	defer unlock()
	h, err := a.storedHealth(ctx, q.h.Name)
	if err != nil || h == nil || h.Scope != q.h.Scope || h.Policy.Version != q.h.Policy.Version {
		return err
	}
	cfg, err := a.loadConfig(ctx)
	if cfg.CodexKeeper.DryRun && q.job != nil {
		q.job.observe = true
	}
	if err != nil || cfg.CodexKeeper.DryRun || healthInstance(cfg) != healthInstance(q.cfg) {
		return err
	}
	before := h.State.restricted()
	next := applyQualityResult(prior, outcome, rounds, time.Now().UnixMilli())
	if outcome != "checking" && q.report.Outcome != nil && len(rounds) > 0 {
		q.report.Outcome[rounds[0].Kind] = next.Phase
	}
	h.State.Incidents[key] = next
	after := h.State.restricted()
	var events []healthNotice
	if outcome == "checking" && (prior.Phase == "" || prior.Phase == "healthy" || prior.Phase == "unknown" || prior.Phase == "observing") {
		events = append(events, healthNotice{"quality", fmt.Sprintf("%s 首次异常，临时优先级上限 %d，正在复测", key, h.Policy.Cap)})
	} else if outcome == "unknown" && prior.Phase != "unknown" {
		events = append(events, healthNotice{"failure", key + " 检测无结论：" + next.Reason})
	} else if next.Phase == "pending" && prior.Phase == "pending" {
		events = append(events, healthNotice{"failure", key + " 复测仍无结论，等待复核"})
	}
	if after {
		h.State.QualityRestore = true
	}
	if before != after || h.Pending != 0 {
		return a.reconcileHealth(ctx, cfg, h, events...)
	}
	return a.saveHealth(ctx, h, events...)
}
func (a *App) qualityHistory(w http.ResponseWriter, r *http.Request, scope string) error {
	ctx := r.Context()
	list := []qualityReport{}
	query := `SELECT model, started_at, finished_at, calls, report, source, run_id, status, run_reason
 FROM (
   SELECT c.model AS model, c.started_at AS started_at, c.finished_at AS finished_at, c.calls AS calls, c.report AS report,
          COALESCE(j.source, 'scheduled') AS source, COALESCE(j.id, '') AS run_id, COALESCE(j.status, 'completed') AS status,
          COALESCE(j.reason, '') AS run_reason
   FROM codex_checks c
   LEFT JOIN codex_quality_runs j ON j.scope = c.scope AND j.cycle = c.cycle
   WHERE c.scope = ?
   UNION ALL
   SELECT '' AS model, j.started_at AS started_at, j.finished_at AS finished_at, j.calls AS calls, '{}' AS report,
          j.source AS source, j.id AS run_id, j.status AS status, COALESCE(j.reason, '') AS run_reason
   FROM codex_quality_runs j
   WHERE j.scope = ? AND j.status <> 'running'
     AND NOT EXISTS (SELECT 1 FROM codex_checks c WHERE c.scope = j.scope AND c.cycle = j.cycle)
 ) h
 WHERE 1 = 1`
	args := []any{scope, scope}
	if model := r.URL.Query().Get("model"); model != "" {
		query += " AND h.model = ?"
		args = append(args, model)
	}
	if cursor, err := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64); err == nil {
		if r.URL.Query().Has("before_model") {
			beforeModel := r.URL.Query().Get("before_model")
			query += " AND (h.started_at < ? OR (h.started_at = ? AND h.model > ?))"
			args = append(args, cursor, cursor, beforeModel)
		} else {
			query += " AND h.started_at < ?"
			args = append(args, cursor)
		}
	}
	const pageSize = 100
	rows, err := a.db.QueryContext(ctx, query+" ORDER BY h.started_at DESC, h.model LIMIT 101", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var entry qualityReport
		var data, model string
		var start, end int64
		var calls int
		var source, id, status, runReason string
		if err = rows.Scan(&model, &start, &end, &calls, &data, &source, &id, &status, &runReason); err != nil {
			return err
		}
		if err = json.Unmarshal([]byte(data), &entry); err != nil {
			return err
		}
		if entry.Outcome == nil {
			entry.Outcome = map[string]string{}
		}
		if entry.Samples == nil {
			entry.Samples = []qualitySample{}
		}
		if entry.Reason == "" && runReason != "" {
			entry.Reason = runReason
		}
		entry.Started, entry.Finished, entry.Calls, entry.Model = start, end, calls, model
		entry.Source, entry.RunID, entry.Status = source, id, status
		list = append(list, entry)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	hasMore := len(list) > pageSize
	if hasMore {
		list = list[:pageSize]
	}
	writeJSON(w, 200, map[string]any{"runs": list, "has_more": hasMore})
	return nil
}
