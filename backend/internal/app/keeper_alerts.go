package app

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"cpa-helper/backend/internal/platform/database"
	"github.com/google/uuid"
)

type alertChannel struct {
	Kind       string   `json:"kind"`
	Enabled    bool     `json:"enabled"`
	Events     []string `json:"events"`
	Template   string   `json:"template"`
	Configured bool     `json:"configured"`
}
type healthAlert struct {
	ID         string            `json:"id"`
	Ref        string            `json:"ref"`
	Name       string            `json:"name,omitempty"`
	Kind       string            `json:"kind"`
	Message    string            `json:"message"`
	At         int64             `json:"created_at"`
	Resolved   int64             `json:"resolved_at"`
	Ack        int64             `json:"ack_at"`
	AckBy      string            `json:"ack_by"`
	Deliveries map[string]string `json:"deliveries"`
}

var alertKinds = []string{"auth", "quality", "failure", "recovered"}
var healthChannels = []string{"inbox", "webhook", "telegram", "email"}

func notifyEnv(key string) string { return strings.TrimSpace(os.Getenv("CPA_HELPER_ALERT_" + key)) }
func channelReady(kind string) bool {
	switch kind {
	case "inbox":
		return true
	case "telegram":
		return notifyEnv("TELEGRAM_TOKEN") != "" && notifyEnv("TELEGRAM_CHAT_ID") != ""
	case "webhook":
		u, e := url.Parse(notifyEnv("WEBHOOK_URL"))
		return e == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
	case "email":
		return notifyEnv("SMTP_ADDR") != "" && notifyEnv("FROM") != "" && notifyEnv("TO") != ""
	}
	return false
}

type channelReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readHealthChannels(ctx context.Context, db channelReader) (map[string]alertChannel, error) {
	channels := map[string]alertChannel{}
	for _, kind := range healthChannels {
		c := alertChannel{Kind: kind, Enabled: kind == "inbox", Events: alertKinds}
		if kind == "webhook" {
			c.Template = `{"text":"{{message}}","event":"{{event}}","id":"{{id}}"}`
		}
		channels[kind] = c
	}
	rows, err := db.QueryContext(ctx, "SELECT kind,config_json FROM keeper_channels")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, data string
		if err = rows.Scan(&k, &data); err != nil {
			return nil, err
		}
		var c alertChannel
		if err = json.Unmarshal([]byte(data), &c); err != nil {
			return nil, err
		}
		channels[k] = c
	}
	for k, c := range channels {
		c.Configured = channelReady(k)
		channels[k] = c
	}
	return channels, rows.Err()
}
func queueHealthAlert(ctx context.Context, tx *database.Tx, scope, key string, n healthNotice) error {
	channels, err := readHealthChannels(ctx, tx)
	if err != nil {
		return err
	}
	id := uuid.NewString()
	now := time.Now().UnixMilli()
	if n.Kind == "auth_recovered" || n.Kind == "quality_recovered" {
		// Resolve only this cause. Other restrictions can remain active.
		if _, err = tx.ExecContext(ctx, "UPDATE keeper_alerts SET resolved_at=? WHERE scope=? AND kind=? AND resolved_at=0", now, scope, strings.TrimSuffix(n.Kind, "_recovered")); err != nil {
			return err
		}
		n.Kind = "recovered"
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO keeper_alerts (id,scope,event_key,kind,message,created_at) VALUES(?,?,?,?,?,?) ON CONFLICT(event_key) DO NOTHING`, id, scope, key, n.Kind, n.Message, now)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count == 0 {
		return nil
	}
	for k, c := range channels {
		if !c.Enabled || !slices.Contains(c.Events, n.Kind) {
			continue
		}
		status := "queued"
		if k == "inbox" {
			status = "sent"
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO keeper_deliveries(alert_id,channel,next_at,status) VALUES (?,?,?,?)", id, k, now, status); err != nil {
			return err
		}
	}
	return nil
}
func (a *App) serviceNotice(ctx context.Context, scope, kind, message string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := healthDigest(scope, kind, strconv.FormatInt(time.Now().Unix()/3600, 10))
	if err = queueHealthAlert(ctx, tx, scope, key, healthNotice{"failure", message}); err != nil {
		return err
	}
	return tx.Commit()
}
func notificationPayload(template string, event healthAlert) ([]byte, error) {
	if len(template) > 4096 || !strings.Contains(template, "{{message}}") {
		return nil, validationError("Webhook 模板应包含 {{message}}，长度不超过 4096 字节")
	}
	escape := func(s string) string { raw, _ := json.Marshal(s); return string(raw[1 : len(raw)-1]) }
	body := strings.NewReplacer("{{message}}", escape("CPA · "+event.Ref+" · "+event.Message), "{{event}}", escape(event.Kind), "{{id}}", escape(event.ID), "{{ref}}", escape(event.Ref)).Replace(template)
	var obj map[string]any
	if json.Unmarshal([]byte(body), &obj) != nil || obj == nil {
		return nil, validationError("请输入有效的 JSON 对象模板")
	}
	return []byte(body), nil
}
func (a *App) handleHealthAlerts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	user, err := a.adminUser(ctx, r)
	if err != nil {
		return err
	}
	channels, err := readHealthChannels(ctx, a.db)
	if err != nil {
		return err
	}
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/alerts"), "/"), "/")
	if len(parts) == 3 && parts[0] == "channels" && parts[1] == "email" && parts[2] == "test" {
		if err = requireMethod(r, "POST"); err != nil {
			return err
		}
		if !channels["email"].Configured || !channels["email"].Enabled {
			return validationError("请先配置并启用邮件渠道")
		}
		if err = a.sendHealthTestMail(ctx); err != nil {
			return err
		}
		writeJSON(w, 200, map[string]string{"status": "sent"})
		return nil
	}
	if len(parts) == 2 && parts[0] == "channels" {
		c, exists := channels[parts[1]]
		if !exists {
			return notFoundError("未知渠道")
		}
		if r.Method == "GET" {
			writeJSON(w, 200, c)
			return nil
		}
		if err = requireMethod(r, "PUT"); err != nil {
			return err
		}
		var edit alertChannel
		if decodeJSON(r, &edit) != nil {
			return validationError("通知配置无效")
		}
		if edit.Enabled && (!c.Configured || len(edit.Events) == 0) {
			return validationError("请先配置服务端渠道并选择通知事件")
		}
		for _, v := range edit.Events {
			if !slices.Contains(alertKinds, v) {
				return validationError("未知事件")
			}
		}
		if c.Kind == "webhook" {
			if _, err = notificationPayload(edit.Template, healthAlert{Message: "模拟消息"}); err != nil {
				return err
			}
			c.Template = edit.Template
		}
		c.Enabled, c.Events = edit.Enabled, edit.Events
		raw, _ := json.Marshal(c)
		_, err = a.db.ExecContext(ctx, "INSERT INTO keeper_channels(kind,config_json) VALUES (?,?) ON CONFLICT(kind) DO UPDATE SET config_json=excluded.config_json", c.Kind, string(raw))
		if err != nil {
			return err
		}
		writeJSON(w, 200, c)
		return nil
	}
	if len(parts) == 2 && (parts[1] == "ack" || parts[1] == "retry") {
		if err = requireMethod(r, "POST"); err != nil {
			return err
		}
		var res sql.Result
		if parts[1] == "ack" {
			res, err = a.db.ExecContext(ctx, "UPDATE keeper_alerts SET ack_at=?,ack_by=? WHERE id=? AND ack_at=0", time.Now().UnixMilli(), user.Username, parts[0])
		} else {
			res, err = a.db.ExecContext(ctx, "UPDATE keeper_deliveries SET attempts=0,next_at=0,status='queued' WHERE alert_id=? AND status='failed'", parts[0])
		}
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		writeJSON(w, 200, map[string]int64{"updated": n})
		return nil
	}
	if err = requireMethod(r, "GET"); err != nil {
		return err
	}
	businessNames := map[string]string{}
	if businessAlertsEnabled() {
		businessNames, _ = a.businessAlertNames(ctx)
	}
	rows, err := a.db.QueryContext(ctx, `SELECT a.id,a.scope,a.kind,a.message,a.created_at,a.resolved_at,a.ack_at,a.ack_by,COALESCE(h.auth_name,''),COALESCE(d.channel,''),COALESCE(d.status,'')
 FROM (SELECT * FROM keeper_alerts ORDER BY created_at DESC,id LIMIT 200) a LEFT JOIN codex_health h ON a.scope=h.scope LEFT JOIN keeper_deliveries d ON d.alert_id=a.id ORDER BY a.created_at DESC,a.id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	list := []healthAlert{}
	for rows.Next() {
		var v healthAlert
		var scope, ch, status string
		if err = rows.Scan(&v.ID, &scope, &v.Kind, &v.Message, &v.At, &v.Resolved, &v.Ack, &v.AckBy, &v.Name, &ch, &status); err != nil {
			return err
		}
		if len(list) == 0 || list[len(list)-1].ID != v.ID {
			v.Ref = alertReference(scope)
			if strings.HasPrefix(scope, businessAlertPrefix) {
				v.Name = businessNames[scope]
			}
			v.Deliveries = map[string]string{}
			list = append(list, v)
		}
		if ch != "" {
			list[len(list)-1].Deliveries[ch] = status
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	writeJSON(w, 200, map[string]any{"events": list, "channels": channels})
	return nil
}
func alertReference(scope string) string {
	if strings.HasPrefix(scope, businessAlertPrefix) {
		rule, hash, _ := strings.Cut(strings.TrimPrefix(scope, businessAlertPrefix), ":")
		return "CPA-" + rule + "-" + hash[:min(len(hash), 8)]
	}
	return "Codex-" + scope[:min(len(scope), 8)]
}
func (a *App) deliverHealth(ctx context.Context, cfg AppConfig) error {
	business := businessAlertsEnabled()
	if cfg.CodexKeeper.DryRun && !business {
		return nil
	}
	query := `SELECT a.id,a.scope,a.kind,a.message,d.channel,d.attempts,a.created_at FROM keeper_deliveries d JOIN keeper_alerts a ON a.id=d.alert_id
 WHERE d.status IN ('queued','retry') AND d.next_at<=?`
	if cfg.CodexKeeper.DryRun {
		query += " AND a.scope LIKE 'business:%'"
	} else if !business {
		query += " AND a.scope NOT LIKE 'business:%'"
	}
	rows, err := a.db.QueryContext(ctx, query+" ORDER BY d.next_at LIMIT 20", time.Now().UnixMilli())
	if err != nil {
		return err
	}
	type job struct {
		event          healthAlert
		channel, scope string
		attempts       int
	}
	var batch []job
	for rows.Next() {
		var j job
		v := &j.event
		if err = rows.Scan(&v.ID, &j.scope, &v.Kind, &v.Message, &j.channel, &j.attempts, &v.At); err != nil {
			rows.Close()
			return err
		}
		v.Ref = alertReference(j.scope)
		batch = append(batch, j)
	}
	rows.Close()
	if err = rows.Err(); err != nil || len(batch) == 0 {
		return err
	}
	channels, err := readHealthChannels(ctx, a.db)
	if err != nil {
		return err
	}
	for _, j := range batch {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c := channels[j.channel]
		v := j.event
		if err = a.db.QueryRowContext(ctx, "SELECT resolved_at FROM keeper_alerts WHERE id=?", v.ID).Scan(&v.Resolved); err != nil {
			return err
		}
		current, err := a.loadConfig(ctx)
		if err != nil {
			return err
		}
		isBusiness := strings.HasPrefix(j.scope, businessAlertPrefix)
		if (isBusiness && !businessAlertsEnabled()) || (!isBusiness && current.CodexKeeper.DryRun) {
			continue
		}
		status := "cancelled"
		if v.Resolved == 0 && c.Enabled && slices.Contains(c.Events, v.Kind) {
			sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err = sendHealthNotice(sendCtx, c, v, a.health.alertTransport)
			cancel()
			status = "sent"
			if err != nil {
				status = "retry"
				if j.attempts >= 4 {
					status = "failed"
				}
			}
		}
		if _, err = a.db.ExecContext(ctx, "UPDATE keeper_deliveries SET attempts=attempts+1,status=?,next_at=? WHERE alert_id=? AND channel=?", status, time.Now().Add(time.Second*time.Duration(30<<min(j.attempts, 5))).UnixMilli(), v.ID, j.channel); err != nil {
			return err
		}
	}
	return nil
}
func sendHealthNotice(ctx context.Context, c alertChannel, v healthAlert, transport http.RoundTripper) error {
	if !channelReady(c.Kind) {
		return errors.New("channel unavailable")
	}
	msg := "CPA · " + v.Ref + " · " + v.Message
	if c.Kind == "email" {
		return sendAlertMail(ctx, msg)
	}
	var endpoint string
	var data []byte
	switch c.Kind {
	case "telegram":
		endpoint = "https://api.telegram.org/bot" + url.PathEscape(notifyEnv("TELEGRAM_TOKEN")) + "/sendMessage"
		data, _ = json.Marshal(map[string]string{"chat_id": notifyEnv("TELEGRAM_CHAT_ID"), "text": msg})
	case "webhook":
		endpoint = notifyEnv("WEBHOOK_URL")
		var err error
		data, err = notificationPayload(c.Template, v)
		if err != nil {
			return err
		}
	default:
		return errors.New("unknown channel")
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", v.ID)
	client := http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("notification transport failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("notification rejected")
	}
	var result struct {
		OK      *bool `json:"ok"`
		Code    int   `json:"code"`
		Errcode int   `json:"errcode"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&result)
	if result.Code != 0 || result.Errcode != 0 || result.OK != nil && !*result.OK || c.Kind == "telegram" && (err != nil || result.OK == nil) {
		return errors.New("notification rejected")
	}
	return nil
}
func (a *App) sendHealthTestMail(ctx context.Context) error {
	a.health.mailTestMu.Lock()
	if time.Since(a.health.lastMailTest) < time.Minute {
		a.health.mailTestMu.Unlock()
		return validationError("请等待一分钟后再发送测试邮件")
	}
	a.health.lastMailTest = time.Now()
	a.health.mailTestMu.Unlock()
	send := a.health.mailTestSender
	if send == nil {
		send = sendAlertMail
	}
	sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := send(sendCtx, "CPA Helper 告警邮件链路测试。此邮件不代表业务异常，不包含凭证或请求内容。"); err != nil {
		return validationError("测试邮件发送失败，请检查服务端 SMTP 配置及连接")
	}
	return nil
}

func sendAlertMail(ctx context.Context, msg string) error {
	addr := notifyEnv("SMTP_ADDR")
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	from, err := mail.ParseAddress(notifyEnv("FROM"))
	if err != nil {
		return err
	}
	to, err := mail.ParseAddress(notifyEnv("TO"))
	if err != nil {
		return err
	}
	dialer := net.Dialer{Timeout: 8 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(9 * time.Second))
	tc := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if port == "465" {
		conn = tls.Client(conn, tc)
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()
	if port != "465" {
		if err = client.StartTLS(tc); err != nil {
			return err
		}
	}
	if user := notifyEnv("SMTP_USER"); user != "" {
		if err = client.Auth(smtp.PlainAuth("", user, notifyEnv("SMTP_PASSWORD"), host)); err != nil {
			return err
		}
	}
	if err = client.Mail(from.Address); err != nil {
		return err
	}
	if err = client.Rcpt(to.Address); err != nil {
		return err
	}
	out, err := client.Data()
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(out, "From: %s\r\nTo: %s\r\nSubject: CPA Helper alert\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n", from.Address, to.Address, msg); err != nil {
		return err
	}
	return out.Close()
}
