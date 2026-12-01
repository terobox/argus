package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/terobox/argus/pkg/protocol"
	"github.com/terobox/argus/server/auth"
)

func changePassword(t *testing.T, h http.Handler, cookie, csrf, current, next string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, h, http.MethodPost, protocol.PasswordPath, cookie, csrf,
		map[string]string{"current_password": current, "new_password": next})
}

func tryLogin(t *testing.T, h http.Handler, username, password string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	req := httptest.NewRequest(http.MethodPost, protocol.LoginPath, bytes.NewReader(body))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code
}

func TestChangePasswordRequiresSessionAndCSRF(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()
	cookie, csrf := login(t, h, "admin", "secret")

	if rr := changePassword(t, h, "", csrf, "secret", "a-much-longer-password"); rr.Code != http.StatusUnauthorized {
		t.Errorf("without session = %d, want 401", rr.Code)
	}
	if rr := changePassword(t, h, cookie, "", "secret", "a-much-longer-password"); rr.Code != http.StatusForbidden {
		t.Errorf("without csrf = %d, want 403", rr.Code)
	}
	if tryLogin(t, h, "admin", "secret") != http.StatusOK {
		t.Fatal("password changed by a refused request")
	}
}

func TestChangePasswordValidation(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()
	cookie, csrf := login(t, h, "admin", "secret")

	tests := []struct {
		name          string
		current, next string
		wantContains  string
	}{
		{"wrong current", "not-the-password", "a-much-longer-password", "current password is incorrect"},
		{"too short", "secret", "short-pass", "at least 12"},
		{"too long", "secret", strings.Repeat("x", 73), "at most 72"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rr := changePassword(t, h, cookie, csrf, tt.current, tt.next)
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), tt.wantContains) {
				t.Fatalf("= %d %q, want 400 containing %q", rr.Code, rr.Body.String(), tt.wantContains)
			}
		})
	}
	if tryLogin(t, h, "admin", "secret") != http.StatusOK {
		t.Fatal("a refused change altered the password")
	}
}

func TestChangePasswordRejectsReuseAndUsername(t *testing.T) {
	srv, store := newTestServer(t)
	// Both the current password and the username are long enough to pass the
	// length rule, so the dedicated checks are what refuse these.
	seedAdmin(t, store, "administrator", "a-long-enough-password")
	h := srv.Handler()
	cookie, csrf := login(t, h, "administrator", "a-long-enough-password")

	rr := changePassword(t, h, cookie, csrf, "a-long-enough-password", "a-long-enough-password")
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "different") {
		t.Errorf("reuse = %d %q, want 400 about being different", rr.Code, rr.Body.String())
	}
	rr = changePassword(t, h, cookie, csrf, "a-long-enough-password", "Administrator")
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "username") {
		t.Errorf("username = %d %q, want 400 about the username", rr.Code, rr.Body.String())
	}
}

func TestChangePasswordEndToEnd(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()

	notified := make(chan auth.LoginEvent, 8)
	srv.auth.SetLoginNotifier(func(ev auth.LoginEvent) { notified <- ev })

	cookie, csrf := login(t, h, "admin", "secret")
	otherCookie, _ := login(t, h, "admin", "secret")

	rr := changePassword(t, h, cookie, csrf, "secret", "correct horse battery staple")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"revoked_sessions":1`) {
		t.Fatalf("change = %d, body=%s", rr.Code, rr.Body.String())
	}

	// New password works, old one does not.
	if got := tryLogin(t, h, "admin", "secret"); got != http.StatusUnauthorized {
		t.Errorf("old password login = %d, want 401", got)
	}
	if got := tryLogin(t, h, "admin", "correct horse battery staple"); got != http.StatusOK {
		t.Errorf("new password login = %d, want 200", got)
	}

	// The caller stays signed in; every other session is gone.
	if rr := doJSON(t, h, http.MethodGet, protocol.SessionsPath, cookie, "", nil); rr.Code != http.StatusOK {
		t.Errorf("own session after change = %d, want 200", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodGet, protocol.SessionsPath, otherCookie, "", nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("other session after change = %d, want 401", rr.Code)
	}

	// The notifier runs on its own goroutine; collect what it was told. Expected:
	// two sign-ins, the password change, and the sign-in with the new password.
	var actions []string
	deadline := time.After(2 * time.Second)
	for len(actions) < 4 {
		select {
		case ev := <-notified:
			actions = append(actions, ev.Action)
			if ev.Action == auth.ActionPasswordChange && !strings.Contains(ev.Detail, "1 other session") {
				t.Errorf("password change notice detail = %q", ev.Detail)
			}
		case <-deadline:
			t.Fatalf("notifications = %v, want 4 (2 logins, 1 password change, 1 login)", actions)
		}
	}
	changes := 0
	for _, a := range actions {
		if a == auth.ActionPasswordChange {
			changes++
		}
	}
	if changes != 1 {
		t.Errorf("password change announced %d times (%v), want once", changes, actions)
	}

	var found bool
	for _, e := range listAudit(t, h, cookie, "").Entries {
		if e.Action == "auth.password_change" && e.OK && strings.Contains(e.Detail, "1 other session") {
			found = true
		}
	}
	if !found {
		t.Fatal("password change not found in the audit log")
	}
}

func TestChangePasswordNotifiesAndAuditsFailure(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()
	cookie, csrf := login(t, h, "admin", "secret")

	if rr := changePassword(t, h, cookie, csrf, "wrong", "a-much-longer-password"); rr.Code != http.StatusBadRequest {
		t.Fatalf("= %d", rr.Code)
	}
	e := listAudit(t, h, cookie, "").Entries[0]
	if e.Action != "auth.password_change" || e.OK || e.Detail != "wrong current password" {
		t.Fatalf("latest entry = %+v, want a failed password_change", e)
	}
}

func TestChangePasswordIsRateLimited(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()
	cookie, csrf := login(t, h, "admin", "secret")

	var last int
	for i := 0; i < 8; i++ {
		last = changePassword(t, h, cookie, csrf, "guess", "a-much-longer-password").Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("after repeated wrong guesses = %d, want 429", last)
	}
	// Even the right password is refused while limited, so the limiter cannot be
	// probed for a correct guess.
	if rr := changePassword(t, h, cookie, csrf, "secret", "a-much-longer-password"); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("correct password while limited = %d, want 429", rr.Code)
	}
}
