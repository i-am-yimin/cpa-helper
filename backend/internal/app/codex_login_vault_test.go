package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCodexLoginVaultTOTPAndParser(t *testing.T) {
	// RFC 6238 Appendix B SHA-1 test vector secret ("12345678901234567890" in Base32).
	const rfcSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	cases := []struct {
		raw  string
		unix int64
		want string
	}{
		{rfcSecret, 59, "287082"},
		{"gezd gnbv-gy3t qojq gezd gnbv gy3t qojq", 1111111109, "081804"},
		{"otpauth://totp/Codex:user@example.com?secret=" + rfcSecret + "&issuer=OpenAI", 1234567890, "005924"},
	}
	for _, tc := range cases {
		norm, decoded, err := normalizeTOTPSecret(tc.raw)
		if err != nil {
			t.Fatalf("normalizeTOTPSecret(%q) error: %v", tc.raw, err)
		}
		if norm != rfcSecret {
			t.Fatalf("normalized secret = %q, want %q", norm, rfcSecret)
		}
		got := generateTOTP(decoded, time.Unix(tc.unix, 0))
		if got.Code != tc.want {
			t.Fatalf("TOTP(%d) = %q, want %q", tc.unix, got.Code, tc.want)
		}
		if got.Period != 30 || got.RemainingSeconds < 1 || got.RemainingSeconds > 30 {
			t.Fatalf("unexpected TOTP metadata: %#v", got)
		}
	}

	if _, _, err := normalizeTOTPSecret("otpauth://totp/NoSecret?issuer=OpenAI"); err == nil {
		t.Fatal("expected error for otpauth URI without secret")
	}
	if _, _, err := normalizeTOTPSecret("not-valid-base32!@#"); err == nil {
		t.Fatal("expected error for invalid base32 secret")
	}

	parsed, err := parseCodexLoginLine("user@example.com----p@ss$word!----gezd gnbv-gy3t qojq gezd gnbv gy3t qojq\r\n")
	if err != nil {
		t.Fatalf("parseCodexLoginLine 3-part failed: %v", err)
	}
	if parsed.Email != "user@example.com" || parsed.Password != "p@ss$word!" || parsed.TOTPSecret != rfcSecret {
		t.Fatalf("unexpected parsed secret: %#v", parsed)
	}

	parsedTwo, err := parseCodexLoginLine("user@example.com----onlypass")
	if err != nil || parsedTwo.Email != "user@example.com" || parsedTwo.Password != "onlypass" || parsedTwo.TOTPSecret != "" || parsedTwo.TwoFAURL != "" {
		t.Fatalf("parseCodexLoginLine 2-part = %#v, %v", parsedTwo, err)
	}

	parsedURL, err := parseCodexLoginLine("user@example.com----onlypass----https://2fa.run/demo?token=secret-url-tok")
	if err != nil || parsedURL.Email != "user@example.com" || parsedURL.Password != "onlypass" || parsedURL.TOTPSecret != "" || parsedURL.TwoFAURL != "https://2fa.run/demo?token=secret-url-tok" {
		t.Fatalf("parseCodexLoginLine URL = %#v, %v", parsedURL, err)
	}

	for _, badURL := range []string{"javascript:alert(1)", "data:text/html,x", "file:///etc/passwd", "https://", "https://2fa.run/\nbad"} {
		if _, err := normalizeTwoFAURL(badURL); err == nil {
			t.Fatalf("expected normalizeTwoFAURL(%q) to fail", badURL)
		}
	}

	for _, bad := range []string{
		"",
		"missing-separator",
		"user@example.com----",
		"----password",
		"a----b----c----d",
		"user@example.com----pw----invalid!!!",
		"user@example.com----pw----http://",
	} {
		if _, err := parseCodexLoginLine(bad); err == nil {
			t.Fatalf("expected parseCodexLoginLine(%q) to fail", bad)
		}
	}
}

func TestCodexLoginVaultEncryptionAndAAD(t *testing.T) {
	t.Setenv(loginVaultEnvKey, "short-key")
	if _, ok := loginVaultKey(); ok {
		t.Fatal("short vault key must be rejected")
	}
	t.Setenv(loginVaultEnvKey, "0123456789abcdef-strong-test-key")
	key, ok := loginVaultKey()
	if !ok {
		t.Fatal("valid vault key should be accepted")
	}

	secret := codexLoginSecret{
		Email:      "user@example.com",
		Password:   "super-secret-password",
		TOTPSecret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ",
	}
	ciphertext, err := encryptCodexLoginSecret(key, "codex-a.json", secret)
	if err != nil {
		t.Fatalf("encrypt failed: %v", err)
	}
	if strings.Contains(ciphertext, secret.Password) || strings.Contains(ciphertext, secret.TOTPSecret) {
		t.Fatal("ciphertext must not contain plaintext secrets")
	}

	decoded, err := decryptCodexLoginSecret(key, "codex-a.json", ciphertext)
	if err != nil || decoded != secret {
		t.Fatalf("decrypt = %#v, %v", decoded, err)
	}
	if _, err := decryptCodexLoginSecret(key, "codex-b.json", ciphertext); err == nil {
		t.Fatal("cross-credential AAD tamper must fail")
	}

	t.Setenv(loginVaultEnvKey, "different-0123456789abcdef-test-key")
	wrongKey, _ := loginVaultKey()
	if _, err := decryptCodexLoginSecret(wrongKey, "codex-a.json", ciphertext); err == nil {
		t.Fatal("wrong key must fail decryption")
	}
}

func TestCodexLoginVaultAPIsAndCleanup(t *testing.T) {
	a := newQuotaTestApp(t)
	ctx := context.Background()
	deletedNames := []string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/v8/management/credentials" || r.URL.Path == "/v0/management/auth-files"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"files": []any{
					map[string]any{"name": "codex-one.json", "provider": "codex", "type": "codex", "email": "one@example.com", "disabled": false, "auth_index": "idx-1"},
					map[string]any{"name": "codex-dup-a.json", "provider": "codex", "type": "codex", "email": "dup@example.com", "disabled": false, "auth_index": "idx-2"},
					map[string]any{"name": "codex-dup-b.json", "provider": "codex", "type": "codex", "email": "DUP@example.com", "disabled": false, "auth_index": "idx-3"},
					map[string]any{"name": "codex-api.json", "provider": "codex", "account_type": "api_key", "email": "api@example.com", "disabled": false, "auth_index": "idx-4"},
				},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/v0/management/auth-files":
			deletedNames = append(deletedNames, r.URL.Query().Get("name"))
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configureKeeperTestCPA(t, a, server.URL, func(c *AppConfig) { c.CodexKeeper.DryRun = false })

	api := a.Routes()
	admin := requestJSONForPricingTest(t, api, http.MethodPost, "/api/auth/setup", map[string]any{"username": "admin", "password": "test-password", "nickname": "Admin"}, nil, nil)
	requestJSONForPricingTest(t, api, http.MethodPost, "/api/users", map[string]any{"username": "viewer", "password": "test-password", "nickname": "Viewer", "is_admin": false}, admin, nil)
	viewer := requestJSONForPricingTest(t, api, http.MethodPost, "/api/auth/login", map[string]any{"username": "viewer", "password": "test-password"}, nil, nil)

	// Missing vault key should refuse writes and report vault_configured=false.
	t.Setenv(loginVaultEnvKey, "")
	reqNoKey := httptest.NewRequest(http.MethodPut, "/api/codex-keeper/accounts/codex-one.json/login-credential", strings.NewReader(`{"raw_line":"one@example.com----secret-pw----GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"}`))
	reqNoKey.Header.Set("Content-Type", "application/json")
	for _, c := range admin {
		reqNoKey.AddCookie(c)
	}
	recNoKey := httptest.NewRecorder()
	api.ServeHTTP(recNoKey, reqNoKey)
	if recNoKey.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PUT without vault key status = %d, want 422", recNoKey.Code)
	}

	// Non-admin cannot access any login-credential endpoint.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/codex-keeper/accounts/codex-one.json/login-credential"},
		{http.MethodPut, "/api/codex-keeper/accounts/codex-one.json/login-credential"},
		{http.MethodDelete, "/api/codex-keeper/accounts/codex-one.json/login-credential"},
		{http.MethodPost, "/api/codex-keeper/accounts/codex-one.json/login-credential/password"},
		{http.MethodPost, "/api/codex-keeper/login-credentials/batch"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(`{}`))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range viewer {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s viewer status = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// Enable vault key and test CRUD.
	t.Setenv(loginVaultEnvKey, "test-vault-master-key-1234567890")
	const rawSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	const rawPassword = "synthetic-password-!@#"

	putBody, _ := json.Marshal(map[string]any{"raw_line": "one@example.com----" + rawPassword + "----" + rawSecret})
	reqPut := httptest.NewRequest(http.MethodPut, "/api/codex-keeper/accounts/codex-one.json/login-credential", bytes.NewReader(putBody))
	reqPut.Header.Set("Content-Type", "application/json")
	for _, c := range admin {
		reqPut.AddCookie(c)
	}
	recPut := httptest.NewRecorder()
	api.ServeHTTP(recPut, reqPut)
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT status = %d body=%s", recPut.Code, recPut.Body.String())
	}
	if recPut.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing Cache-Control: no-store header, got %q", recPut.Header().Get("Cache-Control"))
	}
	if strings.Contains(recPut.Body.String(), rawPassword) || strings.Contains(recPut.Body.String(), rawSecret) {
		t.Fatalf("PUT response leaked secret: %s", recPut.Body.String())
	}

	// GET returns live TOTP and omits password & seed.
	var view codexLoginCredentialView
	reqGet := httptest.NewRequest(http.MethodGet, "/api/codex-keeper/accounts/codex-one.json/login-credential", nil)
	for _, c := range admin {
		reqGet.AddCookie(c)
	}
	recGet := httptest.NewRecorder()
	api.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK || recGet.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET status=%d cc=%q body=%s", recGet.Code, recGet.Header().Get("Cache-Control"), recGet.Body.String())
	}
	if strings.Contains(recGet.Body.String(), rawPassword) || strings.Contains(recGet.Body.String(), rawSecret) {
		t.Fatalf("GET response leaked secret: %s", recGet.Body.String())
	}
	if err := json.Unmarshal(recGet.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.VaultConfigured || !view.Configured || !view.HasPassword || !view.HasTOTP || view.TOTP == nil || len(view.TOTP.Code) != 6 {
		t.Fatalf("unexpected GET view: %#v", view)
	}

	// Verify DB row stores ciphertext, not plaintext.
	var storedCipher string
	if err := a.db.QueryRowContext(ctx, "SELECT ciphertext FROM codex_login_credentials WHERE auth_name='codex-one.json'").Scan(&storedCipher); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedCipher, rawPassword) || strings.Contains(storedCipher, rawSecret) {
		t.Fatal("database row must not store plaintext secrets")
	}

	// Partial PUT leaving password and totp_secret empty preserves existing secrets and adds twofa_url.
	var updated codexLoginCredentialView
	requestJSONForPricingTest(t, api, http.MethodPut, "/api/codex-keeper/accounts/codex-one.json/login-credential", map[string]any{
		"email":     "one@example.com",
		"twofa_url": "https://2fa.run/demo-one",
	}, admin, &updated)
	if !updated.HasPassword || !updated.HasTOTP || !updated.HasTwoFAURL || updated.TwoFAURL != "https://2fa.run/demo-one" {
		t.Fatalf("partial PUT failed to preserve secrets or set twofa_url: %#v", updated)
	}

	// Verify DB row stores twofa_url encrypted, not plaintext.
	if err := a.db.QueryRowContext(ctx, "SELECT ciphertext FROM codex_login_credentials WHERE auth_name='codex-one.json'").Scan(&storedCipher); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedCipher, "https://2fa.run/demo-one") {
		t.Fatal("database row must not store plaintext twofa_url")
	}

	// Clear twofa_url via clear_twofa_url while preserving password and TOTP.
	var cleared codexLoginCredentialView
	requestJSONForPricingTest(t, api, http.MethodPut, "/api/codex-keeper/accounts/codex-one.json/login-credential", map[string]any{
		"email":           "one@example.com",
		"clear_twofa_url": true,
	}, admin, &cleared)
	if !cleared.HasPassword || !cleared.HasTOTP || cleared.HasTwoFAURL || cleared.TwoFAURL != "" {
		t.Fatalf("clear_twofa_url did not clear URL cleanly: %#v", cleared)
	}

	// Reject non-http/https twofa_url.
	reqBadURL := httptest.NewRequest(http.MethodPut, "/api/codex-keeper/accounts/codex-one.json/login-credential", strings.NewReader(`{"email":"one@example.com","twofa_url":"javascript:alert(1)"}`))
	reqBadURL.Header.Set("Content-Type", "application/json")
	for _, c := range admin {
		reqBadURL.AddCookie(c)
	}
	recBadURL := httptest.NewRecorder()
	api.ServeHTTP(recBadURL, reqBadURL)
	if recBadURL.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad twofa_url status = %d, want 422", recBadURL.Code)
	}

	// POST /password returns the password with Cache-Control: no-store.
	reqPW := httptest.NewRequest(http.MethodPost, "/api/codex-keeper/accounts/codex-one.json/login-credential/password", nil)
	for _, c := range admin {
		reqPW.AddCookie(c)
	}
	recPW := httptest.NewRecorder()
	api.ServeHTTP(recPW, reqPW)
	if recPW.Code != http.StatusOK || recPW.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST /password status=%d cc=%q", recPW.Code, recPW.Header().Get("Cache-Control"))
	}
	var pwResp struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(recPW.Body.Bytes(), &pwResp); err != nil || pwResp.Password != rawPassword {
		t.Fatalf("POST /password mismatch: %#v %v", pwResp, err)
	}

	// Health summary exposes vault_configured & login_credentials map only.
	var healthResp struct {
		VaultConfigured  bool            `json:"vault_configured"`
		LoginCredentials map[string]bool `json:"login_credentials"`
	}
	requestJSONForPricingTest(t, api, http.MethodGet, "/api/codex-keeper/health", nil, admin, &healthResp)
	if !healthResp.VaultConfigured || !healthResp.LoginCredentials["codex-one.json"] {
		t.Fatalf("unexpected health summary: %#v", healthResp)
	}

	// Batch import classifies matched, unmatched, ambiguous, and invalid lines without leaking secrets.
	batchText := strings.Join([]string{
		"# comment line",
		"ONE@example.com----new-batch-pass----https://2fa.run/batch-secret-token",
		"missing@example.com----missing-pass----" + rawSecret,
		"dup@example.com----dup-pass----" + rawSecret,
		"api@example.com----api-pass----" + rawSecret,
		"bad-line-no-separator",
	}, "\n")
	reqBatchBody, _ := json.Marshal(map[string]string{"text": batchText})
	reqBatch := httptest.NewRequest(http.MethodPost, "/api/codex-keeper/login-credentials/batch", bytes.NewReader(reqBatchBody))
	reqBatch.Header.Set("Content-Type", "application/json")
	for _, c := range admin {
		reqBatch.AddCookie(c)
	}
	recBatch := httptest.NewRecorder()
	api.ServeHTTP(recBatch, reqBatch)
	if recBatch.Code != http.StatusOK {
		t.Fatalf("batch status=%d body=%s", recBatch.Code, recBatch.Body.String())
	}
	if strings.Contains(recBatch.Body.String(), "new-batch-pass") || strings.Contains(recBatch.Body.String(), rawSecret) || strings.Contains(recBatch.Body.String(), "missing-pass") || strings.Contains(recBatch.Body.String(), "batch-secret-token") {
		t.Fatalf("batch response leaked secrets: %s", recBatch.Body.String())
	}
	var batchResult codexLoginBatchResult
	if err := json.Unmarshal(recBatch.Body.Bytes(), &batchResult); err != nil {
		t.Fatal(err)
	}
	if batchResult.SavedCount != 1 || len(batchResult.Matched) != 1 || batchResult.Matched[0].AuthName != "codex-one.json" ||
		len(batchResult.Unmatched) != 2 || len(batchResult.Ambiguous) != 1 || len(batchResult.Invalid) != 1 {
		t.Fatalf("unexpected batch result: %#v", batchResult)
	}

	// deleteKeeperAccount cleans up codex_login_credentials row.
	if err := a.deleteKeeperAccount(ctx, "codex-one.json"); err != nil {
		t.Fatal(err)
	}
	if len(deletedNames) != 1 || deletedNames[0] != "codex-one.json" {
		t.Fatalf("remote delete not called: %#v", deletedNames)
	}
	var remaining int
	if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM codex_login_credentials WHERE auth_name='codex-one.json'").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("remaining login credential rows = %d, err=%v", remaining, err)
	}

	// Also verify DELETE API works for an existing row.
	if _, err := a.saveCodexLoginCredentialRow(ctx, mustVaultKey(t), "codex-dup-a.json", codexLoginSecret{Email: "dup@example.com", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	requestJSONForPricingTest(t, api, http.MethodDelete, "/api/codex-keeper/accounts/codex-dup-a.json/login-credential", nil, admin, nil)
	if err := a.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM codex_login_credentials WHERE auth_name='codex-dup-a.json'").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("DELETE endpoint left row remaining=%d err=%v", remaining, err)
	}
}

func mustVaultKey(t *testing.T) []byte {
	t.Helper()
	key, ok := loginVaultKey()
	if !ok {
		t.Fatal("vault key not configured")
	}
	return key
}
