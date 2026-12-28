package security

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSessionVersionAndSecureCookie(t *testing.T) {
	secret := "test-secret-0123456789"
	rec := httptest.NewRecorder()
	if err := SetVersionedAuthSessionCookie(rec, 42, secret, "local", "", 3, true); err != nil {
		t.Fatalf("set cookie: %v", err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if !c.Secure || !c.HttpOnly {
		t.Fatalf("expected Secure+HttpOnly cookie, got secure=%v httpOnly=%v", c.Secure, c.HttpOnly)
	}
	id, ok := ReadSessionToken(c.Value, secret)
	if !ok || id == nil || id.UserID == nil || *id.UserID != 42 || id.SessionVersion != 3 {
		t.Fatalf("unexpected identity: ok=%v id=%+v", ok, id)
	}
}

func TestRequestIsSecure(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	if RequestIsSecure(r) {
		t.Fatal("plain HTTP request should not be secure")
	}
	r.Header.Set("X-Forwarded-Proto", "https, http")
	if !RequestIsSecure(r) {
		t.Fatal("X-Forwarded-Proto=https should be secure")
	}
}

func TestAuthRateLimiter(t *testing.T) {
	lim := NewAuthRateLimiter(3, 60)
	for i := range 3 {
		if !lim.Allow("ip:1.2.3.4") {
			t.Fatalf("request %d should be allowed", i+1)
		}
	}
	if lim.Allow("ip:1.2.3.4") {
		t.Fatal("4th immediate request should be rate limited")
	}
	if !lim.Allow("ip:5.6.7.8") {
		t.Fatal("independent IP should be allowed")
	}
}

func TestValidateExternalURLBlocksSSRF(t *testing.T) {
	blocked := []string{
		"http://127.0.0.1:8080/api",
		"http://localhost/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/internal",
		"http://192.168.1.1/router",
		"http://[::1]/loopback",
		"file:///etc/passwd",
		"gopher://127.0.0.1:6379/",
	}
	for _, u := range blocked {
		if err := ValidateExternalURL(context.Background(), u, false); err == nil {
			t.Errorf("expected SSRF block for %q, got nil", u)
		}
	}
	if err := ValidateExternalURL(context.Background(), "https://1.1.1.1/api.json", false); err != nil {
		t.Errorf("expected public IP URL to be allowed, got %v", err)
	}
}
