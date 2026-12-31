package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

type qualitySample struct {
	Calls      int     `json:"calls"`
	Tokens     int     `json:"tokens"`
	Kind       string  `json:"kind"`
	Round      int     `json:"round"`
	Verdict    string  `json:"verdict"`
	Score      *int    `json:"score,omitempty"`
	Baseline   *int    `json:"baseline,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
	Candidate  string  `json:"candidate,omitempty"`
	Reference  string  `json:"reference,omitempty"`
	Reason     string  `json:"reason,omitempty"`
	Detail     string  `json:"detail,omitempty"`
	Passed     []bool  `json:"passed,omitempty"`
}
type qualityReport struct {
	Source   string            `json:"source,omitempty"`
	RunID    string            `json:"run_id,omitempty"`
	Status   string            `json:"status,omitempty"`
	Model    string            `json:"model"`
	Started  int64             `json:"started"`
	Finished int64             `json:"finished"`
	Calls    int               `json:"calls"`
	Tokens   int               `json:"tokens"`
	Samples  []qualitySample   `json:"samples"`
	Outcome  map[string]string `json:"outcome"`
	Reason   string            `json:"reason,omitempty"`
	Version  int64             `json:"version"`
}

func qualityKinds(p qualityPolicy) []string {
	var kinds []string
	if p.Fingerprint {
		kinds = append(kinds, "fingerprint")
	}
	if p.Ability {
		kinds = append(kinds, "ability")
	}
	return kinds
}
func qualityBaseline(values []int) *int {
	if len(values) < 3 {
		return nil
	}
	scores := slices.Clone(values[max(0, len(values)-5):])
	slices.Sort(scores)
	n := len(scores)
	v := (scores[n/2] + scores[(n-1)/2]) / 2
	return &v
}
func scoreQuality(p qualityPolicy, score int, baseline *int) string {
	if score < p.Pass || baseline != nil && *baseline-score >= p.Drop {
		return "bad"
	}
	return "ok"
}
func qualityOutcome(rounds []qualitySample) string {
	bad := map[string]int{}
	good := 0
	for _, r := range rounds {
		switch r.Verdict {
		case "ok":
			good++
		case "bad":
			bad[qualityModelID(r.Candidate)]++
			if bad[qualityModelID(r.Candidate)] >= 2 {
				return "degraded"
			}
		}
	}
	if len(rounds) == 1 && good == 1 || good >= 2 {
		return "healthy"
	}
	if len(rounds) == 1 && rounds[0].Verdict == "unknown" {
		return "unknown"
	}
	return "pending"
}
func applyQualityResult(prior healthIncident, result string, samples []qualitySample, now int64) healthIncident {
	next := prior
	next.Last = now
	next.Reason = ""
	blocked := prior.Phase == "pending" || prior.Phase == "degraded" || prior.Phase == "observing" || prior.Phase == "checking"
	switch result {
	case "healthy":
		if blocked {
			next.Streak++
			if next.Streak < 2 {
				next.Phase = "observing"
				return next
			}
		}
		next.Phase = "healthy"
		next.Streak = 0
		if len(samples) == 1 && samples[0].Score != nil {
			next.History = append(slices.Clone(prior.History), *samples[0].Score)
			next.History = next.History[max(0, len(next.History)-5):]
		}
	case "unknown":
		next.Streak = 0
		if blocked {
			next.Phase = "pending"
		} else {
			next.Phase = "unknown"
		}
		if len(samples) > 0 {
			next.Reason = samples[0].Reason
		}
	default:
		next.Phase = result
		next.Streak = 0
	}
	return next
}

type qualityQuestion struct {
	prompt, answer string
	structured     bool
}

// Parameterized, deterministic answer keys. No execution of model output.
func qualityQuestions() []qualityQuestion {
	n, k := rand.IntN(8)+8, rand.IntN(5)+3
	sum := 0
	for i := 0; i < n; i++ {
		if i%3 != 0 {
			sum += i * k
		}
	}
	a, b := k, n
	for range 6 {
		a, b = b, (a+b)%37
	}
	var pairs int
	for x := 1; x <= n; x++ {
		for y := x + 1; y <= n; y++ {
			if (x+y)%k == 0 {
				pairs++
			}
		}
	}
	var count int
	for i := 1; i <= n*k; i++ {
		if (i%3 == 0) != (i%5 == 0) {
			count++
		}
	}
	return []qualityQuestion{
		{fmt.Sprintf("What does this Python print? Output the integer only.\nprint(sum(i*%d for i in range(%d) if i%%3))", k, n), strconv.Itoa(sum), false},
		{fmt.Sprintf("Output only the integer printed by Python:\na,b=%d,%d\nfor i in range(6): a,b=b,(a+b)%%37\nprint(b)", k, n), strconv.Itoa(b), false},
		{fmt.Sprintf("Count integer pairs 1 <= x < y <= %d such that x+y is divisible by %d. Output only the integer.", n, k), strconv.Itoa(pairs), false},
		{fmt.Sprintf("From 1 through %d inclusive, how many integers are divisible by exactly one of 3 and 5? Return just the integer.", n*k), strconv.Itoa(count), false},
		{fmt.Sprintf("Return exactly a JSON object with keys even, odd. Split [%d,%d,%d,%d,%d] into those two arrays in ascending order. No other text.", n+3, n+2, n+4, n, n+1), qualityJSON(n), true},
	}
}
func qualityJSON(n int) string {
	v := map[string][]int{"even": {}, "odd": {}}
	for i := n; i < n+5; i++ {
		k := "even"
		if i%2 != 0 {
			k = "odd"
		}
		v[k] = append(v[k], i)
	}
	raw, _ := json.Marshal(v)
	return string(raw)
}
func (q qualityQuestion) matches(text string) bool {
	if !q.structured {
		return strings.TrimSpace(text) == q.answer
	}
	var v map[string][]int
	if json.Unmarshal([]byte(text), &v) != nil {
		return false
	}
	raw, _ := json.Marshal(v)
	return string(raw) == q.answer
}
func (a *App) localDetector(ctx context.Context) (*lmfpd.Detector, error) {
	a.health.detectorMu.Lock()
	defer a.health.detectorMu.Unlock()
	if a.health.detector != nil {
		return a.health.detector, nil
	}
	opt := lmfpd.LoadOptions{}
	if path := strings.TrimSpace(os.Getenv("CPA_HELPER_DUBIAS_DIR")); path != "" {
		if strings.Contains(path, "://") {
			return nil, errors.New("expected local directory")
		}
		opt.Sources = []string{path}
	}
	d, err := lmfpd.Load(ctx, opt)
	if err == nil {
		a.health.detector = d
	}
	return d, err
}

var snapshotSuffix = regexp.MustCompile(`(?:-\d{4}-\d{2}-\d{2}|-latest)$`)

func qualityModelID(s string) string {
	return snapshotSuffix.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "")
}
func clipQualityDetail(raw string, maxChars int) string {
	text := strings.TrimSpace(raw)
	if text == "" || maxChars <= 0 {
		return text
	}
	runes := []rune(text)
	if len(runes) <= maxChars {
		return text
	}
	return string(runes[:maxChars]) + "…"
}

func fingerprintMinimumNumbers(expected int) int {
	return max(80, int(math.Ceil(float64(expected)*0.55)))
}

func formatFingerprintDetail(expectedModel string, p qualityPolicy, analysis *lmfpd.Analysis, outputs []lmfpd.Output, respModels []string, verdict, reason string) string {
	var lines []string
	switch {
	case verdict == "bad" && analysis != nil && analysis.Probability != nil:
		lines = append(lines, fmt.Sprintf("模型匹配异常：期望=%s，预测=%s（置信度 %.1f%%，阈值 %d%%）", expectedModel, analysis.Prediction, *analysis.Probability*100, p.Confidence))
	case reason == "insufficient":
		if analysis != nil {
			head := fmt.Sprintf("分析未得出有效分数（decision=%s，有效样本=%d/%d，prediction=%q）", analysis.Decision, analysis.UsedOutputs, max(3, len(outputs)), analysis.Prediction)
			if analysis.Evidence.Reason != "" {
				head += "；" + analysis.Evidence.Reason
			}
			lines = append(lines, head)
		} else {
			lines = append(lines, "分析未得出有效分数（analysis 为空）")
		}
	case reason == "unsupported" && analysis != nil && analysis.Probability != nil:
		lines = append(lines, fmt.Sprintf("参考库未覆盖模型 %s（预测=%s，置信度=%.1f%%）", expectedModel, analysis.Prediction, *analysis.Probability*100))
	case reason == "low_confidence" && analysis != nil && analysis.Probability != nil:
		lines = append(lines, fmt.Sprintf("预测模型 %s 置信度 %.1f%% 低于阈值 %d%%", analysis.Prediction, *analysis.Probability*100, p.Confidence))
	}

	var modelParts []string
	for i, m := range respModels {
		if strings.TrimSpace(m) != "" {
			modelParts = append(modelParts, fmt.Sprintf("#%d=%s", i+1, m))
		}
	}
	if len(modelParts) > 0 {
		lines = append(lines, "上游返回 model: "+strings.Join(modelParts, ", "))
	}

	if analysis != nil && len(analysis.Results) > 0 {
		topN := min(5, len(analysis.Results))
		topParts := make([]string, 0, topN)
		for i := 0; i < topN; i++ {
			v := analysis.Results[i]
			if v.Probability != nil {
				topParts = append(topParts, fmt.Sprintf("#%d %s (%.1f%%, score=%.3f)", i+1, v.Model, *v.Probability*100, v.Score))
			} else {
				topParts = append(topParts, fmt.Sprintf("#%d %s (score=%.3f)", i+1, v.Model, v.Score))
			}
		}
		lines = append(lines, "候选排名: "+strings.Join(topParts, ", "))
		expected := qualityModelID(expectedModel)
		expectedRank := -1
		for i, v := range analysis.Results {
			if qualityModelID(v.Model) == expected {
				expectedRank = i + 1
				break
			}
		}
		if expectedRank > 5 {
			v := analysis.Results[expectedRank-1]
			if v.Probability != nil {
				lines = append(lines, fmt.Sprintf("期望模型排名: #%d %s (%.1f%%, score=%.3f)", expectedRank, v.Model, *v.Probability*100, v.Score))
			} else {
				lines = append(lines, fmt.Sprintf("期望模型排名: #%d %s (score=%.3f)", expectedRank, v.Model, v.Score))
			}
		} else if expectedRank == -1 {
			lines = append(lines, "参考库中未找到期望模型 "+expectedModel)
		}
	}

	if analysis != nil && analysis.Sequence != nil {
		lines = append(lines, fmt.Sprintf("序列特征：model_like=%v，autocorr=%.3f，small_step=%.3f", analysis.Sequence.ModelLike, analysis.Sequence.Autocorrelation, analysis.Sequence.SmallStepShare))
	}

	for i, out := range outputs {
		parsed := len(lmfpd.ParseNumbers(out.Text))
		minReq := fingerprintMinimumNumbers(out.ExpectedCount)
		accepted := parsed >= minReq
		charCount := len([]rune(out.Text))
		statusWord := "通过"
		if !accepted {
			statusWord = "未达标"
		}
		lines = append(lines, fmt.Sprintf("挑战 #%d：有效数字 %d/%d（下限 %d，字符数 %d，%s）", i+1, parsed, out.ExpectedCount, minReq, charCount, statusWord))
		if !accepted || (analysis != nil && analysis.Decision == "not_model") {
			lines = append(lines, "  原始回复："+clipQualityDetail(out.Text, 800))
		}
	}

	return clipQualityDetail(strings.Join(lines, "\n"), 4000)
}

func rankQuality(s *qualitySample, m string, p qualityPolicy, analysis *lmfpd.Analysis) {
	rankQualityWithContext(s, m, p, analysis, nil, nil)
}

func rankQualityWithContext(s *qualitySample, m string, p qualityPolicy, analysis *lmfpd.Analysis, outputs []lmfpd.Output, respModels []string) {
	if analysis == nil || analysis.Prediction == "" || analysis.UsedOutputs != 3 || analysis.Decision != "scored" || analysis.Probability == nil {
		s.Reason = "insufficient"
		s.Detail = formatFingerprintDetail(m, p, analysis, outputs, respModels, s.Verdict, s.Reason)
		return
	}
	s.Candidate = analysis.Prediction
	s.Confidence = *analysis.Probability * 100
	expected := qualityModelID(m)
	covered := false
	for _, v := range analysis.Results {
		if qualityModelID(v.Model) == expected {
			covered = true
			break
		}
	}
	if !covered {
		s.Reason = "unsupported"
		s.Detail = formatFingerprintDetail(m, p, analysis, outputs, respModels, s.Verdict, s.Reason)
		return
	}
	if s.Confidence < float64(p.Confidence) {
		s.Reason = "low_confidence"
		s.Detail = formatFingerprintDetail(m, p, analysis, outputs, respModels, s.Verdict, s.Reason)
		return
	}
	s.Verdict = "ok"
	if qualityModelID(analysis.Prediction) != expected {
		s.Verdict = "bad"
		s.Detail = formatFingerprintDetail(m, p, analysis, outputs, respModels, s.Verdict, s.Reason)
		return
	}
	s.Detail = ""
}

type modelResult struct {
	Status string `json:"status"`
	Model  string `json:"model"`
	Output []struct {
		Content []struct {
			Text string `json:"text"`
			Type string `json:"type"`
		} `json:"content"`
	} `json:"output"`
	Usage struct {
		Total int `json:"total_tokens"`
	} `json:"usage"`
}

type qualityReply struct {
	text, model    string
	tokens         int
	reason, detail string
}

func qualityText(data []byte) (string, int, string) {
	text, tokens, reason, _ := qualityTextDetail(data)
	return text, tokens, reason
}

func qualityTextDetail(data []byte) (string, int, string, string) {
	r := qualityTextMeta(data)
	return r.text, r.tokens, r.reason, r.detail
}

func qualityTextMeta(data []byte) qualityReply {
	var outer struct {
		Status int             `json:"status_code"`
		Body   json.RawMessage `json:"body"`
	}
	if json.Unmarshal(data, &outer) != nil || outer.Status == 0 {
		return qualityReply{reason: "invalid_response", detail: "CPA 响应无法解析或缺少 status_code：" + clipQualityDetail(string(data), 1200)}
	}
	rawBody := strings.TrimSpace(string(outer.Body))
	if strings.HasPrefix(rawBody, "\"") {
		var unquoted string
		if json.Unmarshal(outer.Body, &unquoted) == nil {
			rawBody = strings.TrimSpace(unquoted)
		}
	}
	if outer.Status != 200 {
		detail := fmt.Sprintf("上游返回 HTTP %d", outer.Status)
		if rawBody != "" {
			detail += "：" + clipQualityDetail(rawBody, 1200)
		}
		return qualityReply{reason: "http_" + strconv.Itoa(outer.Status), detail: detail}
	}
	body := strings.TrimSpace(string(outer.Body))
	if strings.HasPrefix(body, "\"") {
		if json.Unmarshal(outer.Body, &body) != nil {
			return qualityReply{reason: "invalid_response", detail: "上游字符串响应解码失败：" + clipQualityDetail(string(outer.Body), 1200)}
		}
	}
	var answer modelResult
	if strings.HasPrefix(strings.TrimSpace(body), "{") {
		if json.Unmarshal([]byte(body), &answer) != nil {
			return qualityReply{reason: "invalid_response", detail: "上游 JSON 响应解析失败：" + clipQualityDetail(body, 1200)}
		}
	} else {
		completed := false
		for _, line := range strings.Split(body, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "[DONE]" {
				continue
			}
			var ev struct {
				Type     string      `json:"type"`
				Response modelResult `json:"response"`
			}
			if json.Unmarshal([]byte(payload), &ev) != nil {
				return qualityReply{reason: "truncated", detail: "SSE 事件解析失败（流中断或截断）：" + clipQualityDetail(payload, 1200)}
			}
			switch ev.Type {
			case "response.failed", "response.incomplete", "error":
				return qualityReply{reason: "incomplete", detail: fmt.Sprintf("上游返回 %s 事件：%s", ev.Type, clipQualityDetail(payload, 1200))}
			case "response.completed":
				completed = true
				answer = ev.Response
			}
		}
		if !completed {
			return qualityReply{reason: "truncated", detail: "SSE 流未收到 response.completed 事件：" + clipQualityDetail(body, 1200)}
		}
	}
	if answer.Status != "completed" {
		return qualityReply{reason: "incomplete", detail: fmt.Sprintf("模型响应状态为 %q（非 completed）：%s", answer.Status, clipQualityDetail(body, 1200))}
	}
	var buf strings.Builder
	for _, v := range answer.Output {
		for _, c := range v.Content {
			if c.Type == "output_text" {
				buf.WriteString(c.Text)
			}
		}
	}
	if strings.TrimSpace(buf.String()) == "" {
		return qualityReply{model: answer.Model, tokens: answer.Usage.Total, reason: "empty", detail: fmt.Sprintf("模型返回 completed 但 output_text 为空（tokens=%d）", answer.Usage.Total)}
	}
	return qualityReply{text: buf.String(), model: answer.Model, tokens: answer.Usage.Total}
}

type qualityProbe struct {
	job    *qualityJob
	app    *App
	cfg    AppConfig
	h      *codexHealth
	cycle  int64
	report *qualityReport
}

func (q *qualityProbe) ask(ctx context.Context, prompt string) (string, string) {
	text, reason, _ := q.askWithDetail(ctx, prompt)
	return text, reason
}

func (q *qualityProbe) askWithDetail(ctx context.Context, prompt string) (string, string, string) {
	r := q.askMeta(ctx, prompt)
	return r.text, r.reason, r.detail
}

func (q *qualityProbe) askMeta(ctx context.Context, prompt string) qualityReply {
	a, h := q.app, q.h
	if strings.Contains(prompt, "$TOKEN$") {
		return qualityReply{reason: "invalid_prompt", detail: "提示词包含保留占位符"}
	}
	cfg, err := a.loadConfig(ctx)
	if err != nil || healthInstance(cfg) != healthInstance(q.cfg) {
		return qualityReply{reason: "stopped", detail: "运行配置已变化"}
	}
	if q.job != nil && cfg.CodexKeeper.DryRun {
		q.job.observe = true
	}
	if _, waiting := a.health.sessions.Load(h.Name); waiting {
		return qualityReply{reason: "stopped", detail: "凭证正在等待重新授权"}
	}
	item, err := a.liveHealthTarget(ctx, cfg, h.Name, h.Scope)
	if errors.Is(err, errHealthManagementAuth) {
		return qualityReply{reason: "management_401", detail: "CPA 管理密钥认证失败（HTTP 401）"}
	}
	if err != nil {
		return qualityReply{reason: "unavailable", detail: "读取目标凭证失败：" + clipQualityDetail(err.Error(), 800)}
	}
	if keeperBool(item["disabled"]) || keeperBool(item["use_siwc"]) || healthLoginRequired(item) {
		return qualityReply{reason: "unavailable", detail: "凭证当前已停用、不支持或需要重新登录"}
	}
	current, err := a.storedHealth(ctx, h.Name)
	manual := q.job != nil && q.job.run.Source == "manual"
	if err != nil || (!manual && (current == nil || current.Scope != h.Scope || current.Policy.Version != h.Policy.Version || !current.Policy.Enabled)) {
		return qualityReply{reason: "stopped", detail: "巡检策略已变更或关闭"}
	}
	if current == nil || current.Scope != h.Scope {
		current = h
	}
	if reason, e := a.qualityGuard(ctx, current, item); e != nil || reason != "" {
		return qualityReply{reason: "stopped", detail: "凭证当前受限：" + reason}
	}
	req, err := json.Marshal(map[string]any{"model": q.report.Model, "store": false, "stream": true, "instructions": "Follow the requested output format exactly.", "input": []any{map[string]any{"role": "user", "content": []any{map[string]string{"type": "input_text", "text": prompt}}}}})
	if err != nil || strings.Contains(string(req), "$TOKEN$") {
		return qualityReply{reason: "invalid_prompt", detail: "请求体序列化失败或包含保留占位符"}
	}
	header := map[string]string{"Authorization": "Bearer $TOKEN$", "Accept": "text/event-stream", "Content-Type": "application/json", "User-Agent": "codex_cli_rs/0.76.0", "originator": "codex_cli_rs"}
	if id := healthAccountID(item); id != "" {
		header["Chatgpt-Account-Id"] = id
	}
	body := map[string]any{"auth_index": healthIndex(item), "method": "POST", "url": "https://chatgpt.com/backend-api/codex/responses", "header": header, "data": string(req)}
	r, err := a.db.ExecContext(ctx, `UPDATE codex_checks SET calls=calls+1 WHERE scope=? AND model=? AND cycle=? AND calls<24 AND finished_at=0`, h.Scope, q.report.Model, q.cycle)
	if err != nil {
		return qualityReply{reason: "budget", detail: "更新调用计数失败：" + clipQualityDetail(err.Error(), 400)}
	}
	if n, _ := r.RowsAffected(); n != 1 {
		return qualityReply{reason: "budget", detail: "本周期单模型调用已达上限（24 次）"}
	}
	q.report.Calls++
	timeoutSec := max(120, cfg.CodexKeeper.CPATimeoutSeconds)
	client := httpClient(time.Duration(timeoutSec) * time.Second)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	start := time.Now()
	resp, data, err := doJSON(ctx, client, http.MethodPost, makeURL(cfg.Collector.CLIProxyURL, "/v8/management/requests/api-call", nil), managementHeaders(cfg.Collector.ManagementKey), body)
	elapsed := time.Since(start).Seconds()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) || strings.Contains(strings.ToLower(err.Error()), "timeout") {
			return qualityReply{reason: "timeout", detail: fmt.Sprintf("请求超时（上限 %ds，已耗时 %.1fs）：%s", timeoutSec, elapsed, clipQualityDetail(err.Error(), 800))}
		}
		return qualityReply{reason: "network", detail: fmt.Sprintf("网络传输错误（耗时 %.1fs）：%s", elapsed, clipQualityDetail(err.Error(), 800))}
	}
	if resp.StatusCode == 401 {
		return qualityReply{reason: "management_401", detail: fmt.Sprintf("CPA 管理接口返回 HTTP 401（耗时 %.1fs）：%s", elapsed, clipQualityDetail(string(data), 800))}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return qualityReply{reason: "network", detail: fmt.Sprintf("CPA /v8/management/requests/api-call 返回 HTTP %d（耗时 %.1fs）：%s", resp.StatusCode, elapsed, clipQualityDetail(string(data), 1200))}
	}
	reply := qualityTextMeta(data)
	q.report.Tokens += reply.tokens
	if reply.reason == "http_401" && (q.job == nil || !q.job.observe) {
		if fresh, e := a.loadConfig(ctx); e == nil && healthInstance(fresh) == healthInstance(cfg) {
			_ = a.enqueueHealthRenewal(ctx, fresh, h.Name, healthIndex(item), healthDigest(h.Scope, q.report.Model, strconv.FormatInt(q.cycle, 10)), time.Now())
		}
	}
	if reply.reason != "" && reply.detail != "" {
		reply.detail = fmt.Sprintf("（耗时 %.1fs）%s", elapsed, reply.detail)
	}
	return reply
}
func (q *qualityProbe) sample(ctx context.Context, kind string, round int, prior healthIncident) qualitySample {
	s := qualitySample{Kind: kind, Round: round, Verdict: "unknown"}
	if kind == "ability" {
		s.Baseline = qualityBaseline(prior.History)
		s.Reference = "codex-questions-v1"
		score := 0
		questions := qualityQuestions()
		var respModels []string
		var failedLines []string
		for i, task := range questions {
			reply := q.askMeta(ctx, task.prompt)
			if reply.reason != "" {
				s.Reason = reply.reason
				if reply.detail != "" {
					s.Detail = fmt.Sprintf("第 %d/%d 题失败：%s", i+1, len(questions), reply.detail)
				} else {
					s.Detail = fmt.Sprintf("第 %d/%d 题失败（%s）", i+1, len(questions), reply.reason)
				}
				return s
			}
			respModels = append(respModels, reply.model)
			passed := task.matches(reply.text)
			s.Passed = append(s.Passed, passed)
			if passed {
				score += 20
			} else {
				failedLines = append(failedLines, fmt.Sprintf("Q%d: 期望=%s | 实际=%s", i+1, task.answer, clipQualityDetail(reply.text, 400)))
			}
		}
		s.Score = &score
		s.Verdict = scoreQuality(q.h.Policy, score, s.Baseline)
		if s.Verdict == "bad" {
			lines := []string{fmt.Sprintf("得分 %d/100（及格线 %d）", score, q.h.Policy.Pass)}
			if s.Baseline != nil {
				lines = append(lines, fmt.Sprintf("历史基线 %d/100（下降 %d 分，下降阈值 %d 分）", *s.Baseline, *s.Baseline-score, q.h.Policy.Drop))
			}
			var modelParts []string
			for i, m := range respModels {
				if strings.TrimSpace(m) != "" {
					modelParts = append(modelParts, fmt.Sprintf("#%d=%s", i+1, m))
				}
			}
			if len(modelParts) > 0 {
				lines = append(lines, "上游返回 model: "+strings.Join(modelParts, ", "))
			}
			lines = append(lines, failedLines...)
			s.Detail = clipQualityDetail(strings.Join(lines, "\n"), 3200)
		}
		return s
	}
	d, err := q.app.localDetector(ctx)
	if err != nil {
		s.Reason = "reference"
		s.Detail = "加载本地指纹参考库失败：" + clipQualityDetail(err.Error(), 800)
		return s
	}
	s.Reference = d.BuiltAt()
	tasks, err := lmfpd.GenerateChallenges(3)
	if err != nil {
		s.Reason = "reference"
		s.Detail = "生成指纹挑战题失败：" + clipQualityDetail(err.Error(), 800)
		return s
	}
	var outputs []lmfpd.Output
	var respModels []string
	for i, task := range tasks {
		reply := q.askMeta(ctx, task.Prompt)
		if reply.reason != "" {
			s.Reason = reply.reason
			if reply.detail != "" {
				s.Detail = fmt.Sprintf("第 %d/%d 次挑战失败：%s", i+1, len(tasks), reply.detail)
			} else {
				s.Detail = fmt.Sprintf("第 %d/%d 次挑战失败（%s）", i+1, len(tasks), reply.reason)
			}
			return s
		}
		respModels = append(respModels, reply.model)
		outputs = append(outputs, lmfpd.Output{Text: reply.text, ExpectedCount: task.ExpectedCount})
	}
	q.app.health.detectorMu.Lock()
	analysis, err := d.Analyze(outputs, true)
	q.app.health.detectorMu.Unlock()
	if err != nil {
		s.Reason = "insufficient"
		s.Detail = "指纹分析失败：" + clipQualityDetail(err.Error(), 800)
		return s
	}
	rankQualityWithContext(&s, q.report.Model, q.h.Policy, analysis, outputs, respModels)
	return s
}
