package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPhase1SecurityHardening(t *testing.T) {
	t.Setenv("CPA_HELPER_DATA_DIR", t.TempDir())
	app, err := NewWithOptions(t.Context(), NewOptions{Migrate: true})
	if err != nil {
		t.Fatalf("NewWithOptions: %v", err)
	}
	defer app.Close()

	handler := app.Routes()

	// 1. First admin setup issues versioned session cookie.
	cookies := requestJSONForPricingTest(t, handler, http.MethodPost, "/api/auth/setup", map[string]any{
		"username": "admin",
		"password": "StrongPassword123!",
		"nickname": "Admin",
	}, nil, nil)
	if len(cookies) == 0 {
		t.Fatal("expected session cookie after setup")
	}

	// 2. PUT /api/settings stores management_key, GET /api/settings never echoes plaintext.
	var savedSettings map[string]any
	requestJSONForPricingTest(t, handler, http.MethodPut, "/api/settings", map[string]any{
		"management_key": "super-secret-mgmt-key",
	}, cookies, &savedSettings)
	if savedSettings["management_key"] != "" {
		t.Fatalf("expected empty management_key in response, got %v", savedSettings["management_key"])
	}
	if savedSettings["management_key_set"] != true {
		t.Fatalf("expected management_key_set=true, got %v", savedSettings["management_key_set"])
	}

	// Updating another setting with blank management_key preserves stored secret.
	requestJSONForPricingTest(t, handler, http.MethodPut, "/api/settings", map[string]any{
		"brand_name_en":  "CPA Liquid",
		"management_key": "",
	}, cookies, &savedSettings)
	if savedSettings["management_key_set"] != true {
		t.Fatalf("expected management_key_set to stay true on blank update")
	}

	// 3. Changing password revokes the old session cookie immediately.
	oldCookies := append([]*http.Cookie(nil), cookies...)
	allAfterChange := requestJSONForPricingTest(t, handler, http.MethodPost, "/api/auth/change-credentials", map[string]any{
		"current_password": "StrongPassword123!",
		"password":         "NewerStrongPass456!",
	}, oldCookies, nil)
	newCookies := allAfterChange[len(allAfterChange)-1:]
	if len(newCookies) == 0 || newCookies[0].Value == oldCookies[0].Value {
		t.Fatal("expected refreshed session cookie after password change")
	}

	oldReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	for _, c := range oldCookies {
		oldReq.AddCookie(c)
	}
	oldRec := httptest.NewRecorder()
	handler.ServeHTTP(oldRec, oldReq)
	if oldRec.Code != http.StatusUnauthorized {
		t.Fatalf("old cookie after password change returned %d, want 401", oldRec.Code)
	}

	// New cookie works.
	newReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	for _, c := range newCookies {
		newReq.AddCookie(c)
	}
	newRec := httptest.NewRecorder()
	handler.ServeHTTP(newRec, newReq)
	if newRec.Code != http.StatusOK {
		t.Fatalf("new cookie returned %d, want 200", newRec.Code)
	}

	// 4. Cross-site mutating request is blocked by CSRF guard.
	csrfReq := httptest.NewRequest(http.MethodPost, "/api/auth/logout", strings.NewReader(`{}`))
	csrfReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csrfRec := httptest.NewRecorder()
	handler.ServeHTTP(csrfRec, csrfReq)
	if csrfRec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST returned %d, want 403", csrfRec.Code)
	}

	// 5. Logout bumps session_version and revokes cookie server-side.
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	for _, c := range newCookies {
		logoutReq.AddCookie(c)
	}
	logoutRec := httptest.NewRecorder()
	handler.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("logout returned %d, want 200", logoutRec.Code)
	}

	replayReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	for _, c := range newCookies {
		replayReq.AddCookie(c)
	}
	replayRec := httptest.NewRecorder()
	handler.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed cookie after logout returned %d, want 401", replayRec.Code)
	}
}
