package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"

	"cpa-helper/backend/internal/platform/database"
)

const oidcLinkTTL = 10 * time.Minute

// Only the no-store browser page renders the code. Never include it in Error() or the admin API.
type oidcLinkPending struct {
	*AppError
	code string
}

func (e *oidcLinkPending) Unwrap() error { return e.AppError }

type oidcLinkReview struct {
	RequestID string `json:"request_id"`
	Issuer    string `json:"issuer"`
	Subject   string `json:"subject"`
	ExpiresAt int64  `json:"expires_at"`
}

// Called only for a verified OIDC callback. Persist a request, not a session or identity.
func requestOIDCLink(ctx context.Context, tx *database.Tx, cfg OIDCConfig, id int, username, subject string) error {
	requestID, err := createSecret()
	if err != nil {
		return err
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	code := strings.ToUpper(hex.EncodeToString(random[:]))
	if _, err := tx.ExecContext(ctx, `INSERT INTO oidc_link_requests
        (user_id, request_id, username, issuer, subject, config_hash, code_hash, expires_at)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?)
        ON CONFLICT(user_id) DO UPDATE SET request_id = excluded.request_id, username = excluded.username,
        issuer = excluded.issuer, subject = excluded.subject, config_hash = excluded.config_hash,
        code_hash = excluded.code_hash, expires_at = excluded.expires_at`,
		id, requestID, username, cfg.Issuer, subject, oidcConfigHash(cfg), hashAPIKey(code), time.Now().Add(oidcLinkTTL).Unix()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return &oidcLinkPending{conflictError("已有同名本地账号，请联系管理员核实身份并绑定 OIDC。"), code}
}

func (a *App) pendingOIDCLinks(ctx context.Context) (map[int]*oidcLinkReview, error) {
	cfg, err := a.loadConfig(ctx)
	if err != nil || !cfg.OIDC.Enabled {
		return nil, err
	}
	rows, err := a.db.QueryContext(ctx, `SELECT p.user_id, p.request_id, p.issuer, p.subject, p.expires_at
        FROM oidc_link_requests p JOIN users u ON u.id = p.user_id AND u.username = p.username
        WHERE p.expires_at > ? AND p.config_hash = ? AND u.disabled_at IS NULL AND u.is_admin = 0 AND u.cas_bound = 0
        AND NOT EXISTS (SELECT 1 FROM oidc_identities i WHERE i.user_id = u.id OR (i.issuer = p.issuer AND i.subject = p.subject))`,
		time.Now().Unix(), oidcConfigHash(cfg.OIDC))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	links := make(map[int]*oidcLinkReview)
	for rows.Next() {
		var id int
		var review oidcLinkReview
		if err := rows.Scan(&id, &review.RequestID, &review.Issuer, &review.Subject, &review.ExpiresAt); err != nil {
			return nil, err
		}
		links[id] = &review
	}
	return links, rows.Err()
}

func (a *App) approveOIDCLink(w http.ResponseWriter, r *http.Request, adminID, userID int) error {
	if err := requireMethod(r, http.MethodPost); err != nil {
		return err
	}
	ctx := r.Context()
	cfg, err := a.loadConfig(ctx)
	if err != nil {
		return err
	}
	origin := r.Header.Get("Origin")
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !cfg.OIDC.Enabled || contentType != "application/json" || (origin != "" && origin != cfg.OIDC.PublicURL) || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return forbiddenError("不允许此 OIDC 绑定请求")
	}
	var payload struct {
		RequestID string `json:"request_id"`
		Code      string `json:"code"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		return err
	}
	code := strings.ToUpper(strings.TrimSpace(payload.Code))
	invalid := conflictError("绑定码不正确、申请已失效或账号状态已变更，请刷新后重试")
	if len(code) != 16 || payload.RequestID == "" {
		return invalid
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Consume the exact reviewed request, then recheck local eligibility in the insert.
	// Both identity uniqueness constraints are enforced even under concurrent approvals.
	var subject, username string
	err = tx.QueryRowContext(ctx, `DELETE FROM oidc_link_requests WHERE user_id = ? AND request_id = ?
        AND issuer = ? AND config_hash = ? AND code_hash = ? AND expires_at > ? RETURNING subject, username`,
		userID, payload.RequestID, cfg.OIDC.Issuer, oidcConfigHash(cfg.OIDC), hashAPIKey(code), time.Now().Unix()).Scan(&subject, &username)
	if errors.Is(err, sql.ErrNoRows) {
		return invalid
	}
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO oidc_identities (issuer,subject,user_id)
        SELECT ?,?,id FROM users WHERE id = ? AND username = ? AND disabled_at IS NULL AND is_admin = 0 AND cas_bound = 0
        ON CONFLICT DO NOTHING`, cfg.OIDC.Issuer, subject, userID, username)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return invalid
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	log.Printf("OIDC identity link approved: admin_id=%d user_id=%d", adminID, userID)
	writeNoContent(w)
	return nil
}
