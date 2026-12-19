package dashboard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/admin"
)

// TestRequireAuthBranchesOnSource pins the session gate to the request
// source: private passes without a cookie, public without a cookie gets
// 401. Same handler instance serves both listeners.
func TestRequireAuthBranchesOnSource(t *testing.T) {
	handler := &Handler{}
	called := false
	next := func(http.ResponseWriter, *http.Request) { called = true }

	private := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/providers", nil)
	private = private.WithContext(requestsource.ContextWithSource(private.Context(), requestsource.RequestSourcePrivate))
	handler.requireAuth(next)(httptest.NewRecorder(), private)
	if !called {
		t.Fatal("private source: next not called, want auth bypassed")
	}

	public := httptest.NewRequest(http.MethodGet, "/api/llm-router/dashboard/providers", nil)
	recorder := httptest.NewRecorder()
	handler.requireAuth(next)(recorder, public)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("public source without cookie: got %d, want 401", recorder.Code)
	}
}

// TestSetSessionCookieLifetime pins the remember-me contract: a remembered
// session gets a persistent cookie, any other a browser-session cookie.
func TestSetSessionCookieLifetime(t *testing.T) {
	expiresAt := time.Now().Add(time.Hour)
	request := httptest.NewRequest(http.MethodPost, "/api/llm-router/login", nil)

	recorder := httptest.NewRecorder()
	setSessionCookie(recorder, request, "token", admin.Session{ExpiresAt: expiresAt, RememberMe: true})
	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Expires.IsZero() {
		t.Fatalf("remembered session: want a persistent cookie, got %+v", cookies)
	}

	recorder = httptest.NewRecorder()
	setSessionCookie(recorder, request, "token", admin.Session{ExpiresAt: expiresAt})
	cookies = recorder.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Expires.IsZero() || cookies[0].MaxAge != 0 {
		t.Fatalf("session without remember me: want a browser-session cookie, got %+v", cookies)
	}
}

func TestDashboardJSONEndpointsRejectOversizedBodies(t *testing.T) {
	handler := &Handler{loginLimiter: newLoginLimiter()}
	oversized := append([]byte(`{"password":"`), bytes.Repeat([]byte("a"), maxDashboardJSONBytes+1024)...)
	oversized = append(oversized, []byte(`"}`)...)

	loginReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/login", bytes.NewReader(oversized))
	loginRec := httptest.NewRecorder()
	handler.apiLogin(loginRec, loginReq)
	if loginRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("login oversized status = %d, want 413", loginRec.Code)
	}

	pwReq := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/admin/password", bytes.NewReader(oversized))
	pwRec := httptest.NewRecorder()
	handler.apiAdminChangePassword(pwRec, pwReq)
	if pwRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("change password oversized status = %d, want 413", pwRec.Code)
	}
}

func TestChangePasswordThrottlesWrongCurrentPassword(t *testing.T) {
	parameters := buildWiredParams(t)
	if err := parameters.AdminSvc.SetPassword(t.Context(), "correct-password-123"); err != nil {
		t.Fatalf("set password: %v", err)
	}
	handler, err := New(parameters)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for i := 0; i < loginFreeFailures; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/admin/password", bytes.NewBufferString(`{"current_password":"wrong","new_password":"new-password-456"}`))
		req.RemoteAddr = "198.51.100.42:12345"
		rec := httptest.NewRecorder()
		handler.apiAdminChangePassword(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d, want 401", i+1, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/llm-router/dashboard/admin/password", bytes.NewBufferString(`{"current_password":"wrong","new_password":"new-password-456"}`))
	req.RemoteAddr = "198.51.100.42:12345"
	rec := httptest.NewRecorder()
	handler.apiAdminChangePassword(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("throttled attempt status = %d, want 429", rec.Code)
	}
}
