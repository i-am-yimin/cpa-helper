package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestOIDCAdminLink(t *testing.T) {
	a := newQuotaTestApp(t)
	p := newOIDCTestProvider(t)
	cfg := oidcTestConfig(t, a, p)
	ctx := context.Background()
	cfg.CAS.Enabled = false
	if err := a.saveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	admin := seedQuotaTestUser(t, a, "local-admin")
	id := seedQuotaTestUser(t, a, "sso-member")
	seedQuotaTestAPIKey(t, a, id, "sk-preserved")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := a.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE users SET is_admin = 1 WHERE id = ?", admin)
	cookies := func(uid int) []*http.Cookie {
		r := httptest.NewRecorder()
		if err := setSessionCookie(r, uid, cfg.SessionSecret); err != nil {
			t.Fatal(err)
		}
		return r.Result().Cookies()
	}
	staff := cookies(admin)
	url := fmt.Sprintf("/api/users/%d/oidc-link", id)
	start := func() map[string]string {
		t.Helper()
		target, flow := oidcTestStart(t, a, p, "/")
		res := oidcTestCallback(t, a, target, flow)
		match := regexp.MustCompile(`<strong>([0-9A-F]{16})</strong>`).FindStringSubmatch(res.Body.String())
		if res.Code != 409 || len(match) != 2 || res.Header().Get("Cache-Control") != "no-store" || strings.Contains(res.Body.String(), "subject-one") {
			t.Fatalf("unexpected link page: %d", res.Code)
		}
		list := oidcTestRequest(t, a, "GET", "/api/users", nil, staff)
		var users []UserSummaryResponse
		if list.Code != 200 || json.Unmarshal(list.Body.Bytes(), &users) != nil || strings.Contains(list.Body.String(), match[1]) {
			t.Fatalf("invalid admin list: %d", list.Code)
		}
		for _, u := range users {
			if u.ID == id && u.OIDCLink != nil && u.OIDCLink.Subject == "subject-one" && u.OIDCLink.Issuer == cfg.OIDC.Issuer {
				return map[string]string{"request_id": u.OIDCLink.RequestID, "code": match[1]}
			}
		}
		t.Fatal("missing verified request")
		return nil
	}
	approve := func(payload map[string]string, auth []*http.Cookie, want int) {
		t.Helper()
		r := oidcTestRequest(t, a, "POST", url, payload, auth)
		if r.Code != want {
			t.Fatalf("approval: %d want %d %s", r.Code, want, r.Body.String())
		}
	}
	old := start()
	req := start()
	approve(old, staff, 409)
	approve(req, nil, 401)
	approve(req, cookies(id), 403)
	approve(map[string]string{"request_id": req["request_id"], "code": "invalid-code-000"}, staff, 409)
	exec("UPDATE users SET is_admin = 1 WHERE id = ?", id)
	approve(req, staff, 409)
	exec("UPDATE users SET is_admin = 0, disabled_at = 'disabled' WHERE id = ?", id)
	approve(req, staff, 409)
	exec("UPDATE users SET disabled_at = NULL WHERE id = ?", id)
	exec("UPDATE oidc_link_requests SET expires_at = 0")
	approve(req, staff, 409)
	req = start()
	cfg.OIDC.ClientID = "other-client"
	if err := a.saveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	approve(req, staff, 409)
	cfg.OIDC.ClientID = "helper"
	if err := a.saveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO oidc_identities (issuer,subject,user_id) VALUES (?, 'other', ?)", cfg.OIDC.Issuer, id)
	approve(req, staff, 409)
	exec("DELETE FROM oidc_identities WHERE user_id = ?", id)
	approve(req, staff, 204)
	approve(req, staff, 409)
	target, flow := oidcTestStart(t, a, p, "/")
	res := oidcTestCallback(t, a, target, flow)
	if res.Code != 302 {
		t.Fatalf("login after approval: %d", res.Code)
	}
	me := oidcTestRequest(t, a, "GET", "/api/auth/me", nil, res.Result().Cookies())
	var user AuthUser
	if err := json.Unmarshal(me.Body.Bytes(), &user); err != nil || user.ID != id || user.IsAdmin || user.CASBound || !user.OIDCBound {
		t.Fatalf("incorrect linked account: %+v %v", user, err)
	}
	var count int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM user_api_keys WHERE user_id = ?", id).Scan(&count); err != nil || count != 1 {
		t.Fatal("key ownership changed")
	}
	for _, name := range []string{"local-admin", "sso-member"} {
		_, err := a.resolveOIDCUser(ctx, cfg, "different-subject", casProfile{Username: name})
		var pending *oidcLinkPending
		if err == nil || errors.As(err, &pending) {
			t.Fatal("administrator or existing identity should not allow linking")
		}
	}
}
