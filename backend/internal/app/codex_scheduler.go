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

func (a *App) startHealth(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	a.health.cancel = cancel
	loop := func(delay time.Duration, fn func(context.Context, AppConfig) error) {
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
				if err == nil && !cfg.CodexKeeper.DryRun {
					err = fn(ctx, cfg)
				}
				if err != nil && ctx.Err() == nil {
					log.Print("codex health: background check incomplete")
				}
			}
		}()
	}
	loop(3*time.Second, a.renewHealth)
	loop(10*time.Second, a.qualityTick)
	loop(5*time.Second, a.deliverHealth)
	loop(time.Minute, a.repairHealth)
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
func (a *App) claimQuality(ctx context.Context, cfg AppConfig, name string) (*codexHealth, int64, error) {
	unlock := a.lockCodexAuth(name)
	defer unlock()
	h, err := a.storedHealth(ctx, name)
	now := time.Now().UnixMilli()
	if err != nil || h == nil || !h.Policy.Enabled || h.Next <= 0 || h.Next > now || cfg.CodexKeeper.DryRun {
		return nil, 0, err
	}
	if err = h.Policy.validate(); err != nil {
		return nil, 0, err
	}
	cycle := h.Next
	next := now + int64(h.Policy.Minutes)*60000
	result, err := a.db.ExecContext(ctx, "UPDATE codex_health SET next_due=? WHERE auth_name=? AND scope=? AND next_due=?", next, name, h.Scope, cycle)
	if err != nil {
		return nil, 0, err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return nil, 0, nil
	}
	h.Next = next
	if _, waiting := a.health.sessions.Load(name); waiting || h.State.Auth != "" || h.Pending != 0 {
		return nil, 0, nil
	}
	p, err := a.getCodexQuotaPolicy(ctx, name)
	if err != nil || p.Paused || p.ManualDisabled || p.CredentialBlocked {
		return nil, 0, err
	}
	if cd, err := a.getKeeperCooldown(ctx, name); err != nil || cd != nil {
		return nil, 0, err
	}
	item, err := a.liveHealthTarget(ctx, cfg, name, h.Scope)
	if err != nil {
		return nil, 0, a.serviceNotice(ctx, h.Scope, "target", "无法唯一定位 Codex 凭证，已跳过检测")
	}
	if healthLoginRequired(item) {
		return nil, 0, a.requireLogin(ctx, cfg, h)
	}
	if keeperBool(item["disabled"]) {
		return nil, 0, nil
	}
	return h, cycle, nil
}
func (a *App) qualityCycle(ctx context.Context, cfg AppConfig, name string) error {
	h, cycle, err := a.claimQuality(ctx, cfg, name)
	if err != nil || h == nil {
		return err
	}
	var failures error
	available, e := a.listKeeperRemoteAuthFileModels(ctx, cfg, name)
	if e != nil {
		return a.serviceNotice(ctx, h.Scope, "models", "无法核对当前凭证的模型列表，已跳过检测")
	}
	models := map[string]bool{}
	for _, item := range available {
		models[keeperString(item["id"])] = true
	}
	for _, m := range h.Policy.Models {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		report := &qualityReport{Model: m, Version: h.Policy.Version, Started: time.Now().UnixMilli(), Outcome: map[string]string{}, Samples: []qualitySample{}}
		q := &qualityProbe{app: a, h: h, cfg: cfg, cycle: cycle, report: report}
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
					report.Finished = time.Now().UnixMilli()
					return errors.Join(failures, q.persist(ctx))
				}
			}
		}
		report.Finished = time.Now().UnixMilli()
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
	a := q.app
	unlock := a.lockCodexAuth(q.h.Name)
	defer unlock()
	h, err := a.storedHealth(ctx, q.h.Name)
	if err != nil || h == nil || h.Scope != q.h.Scope || h.Policy.Version != q.h.Policy.Version {
		return err
	}
	cfg, err := a.loadConfig(ctx)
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
func (a *App) qualityHistory(w http.ResponseWriter, r *http.Request, name string) error {
	ctx := r.Context()
	h, err := a.storedHealth(ctx, name)
	if err != nil {
		return err
	}
	list := []qualityReport{}
	if h != nil {
		query := "SELECT model,started_at,finished_at,calls,report FROM codex_checks WHERE scope=?"
		args := []any{h.Scope}
		if model := r.URL.Query().Get("model"); model != "" {
			query += " AND model=?"
			args = append(args, model)
		}
		if cursor, err := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64); err == nil {
			query += " AND started_at<?"
			args = append(args, cursor)
		}
		rows, err := a.db.QueryContext(ctx, query+" ORDER BY started_at DESC LIMIT 50", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var entry qualityReport
			var data, model string
			var start, end int64
			var calls int
			if err = rows.Scan(&model, &start, &end, &calls, &data); err != nil {
				return err
			}
			if err = json.Unmarshal([]byte(data), &entry); err != nil {
				return err
			}
			entry.Started, entry.Finished, entry.Calls, entry.Model = start, end, calls, model
			list = append(list, entry)
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	writeJSON(w, 200, map[string]any{"runs": list})
	return nil
}
