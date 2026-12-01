package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newAuthWithAdmin(t *testing.T) (*Auth, func(remote, ua, cfIP, user, pass string) *httptest.ResponseRecorder) {
	t.Helper()
	s := openStore(t)
	if _, err := Bootstrap(context.Background(), s, "admin", "correct-horse"); err != nil {
		t.Fatal(err)
	}
	a := New(s, slog.New(slog.NewTextHandler(io.Discard, nil)), false, time.Hour)
	attempt := func(remote, ua, cfIP, user, pass string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(body))
		req.RemoteAddr = remote
		req.Header.Set("User-Agent", ua)
		if cfIP != "" {
			req.Header.Set("CF-Connecting-IP", cfIP)
		}
		rr := httptest.NewRecorder()
		a.HandleLogin(rr, req)
		return rr
	}
	return a, attempt
}

func TestClientIP(t *testing.T) {
	mk := func(remote string, hdr map[string]string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remote
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		return r
	}
	tests := []struct {
		name string
		req  *http.Request
		want string
	}{
		{"direct peer, no headers", mk("203.0.113.5:4000", nil), "203.0.113.5"},
		{"public peer cannot forge", mk("203.0.113.5:4000", map[string]string{"CF-Connecting-IP": "1.2.3.4", "X-Real-IP": "5.6.7.8"}), "203.0.113.5"},
		{"proxy on loopback uses CF header", mk("127.0.0.1:4000", map[string]string{"CF-Connecting-IP": "95.169.12.233", "X-Real-IP": "172.64.0.1"}), "95.169.12.233"},
		{"proxy on loopback falls back to X-Real-IP", mk("127.0.0.1:4000", map[string]string{"X-Real-IP": "198.51.100.2"}), "198.51.100.2"},
		{"proxy on private address", mk("10.0.0.5:4000", map[string]string{"CF-Connecting-IP": "2600:1006::1"}), "2600:1006::1"},
		{"garbage header ignored", mk("127.0.0.1:4000", map[string]string{"CF-Connecting-IP": "not-an-ip"}), "127.0.0.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ClientIP(tt.req); got != tt.want {
				t.Fatalf("ClientIP = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTruncateKeepsValidUTF8(t *testing.T) {
	// "é" is two bytes; cutting at 3 bytes would split the second one.
	got := truncate("aaé"+"é", 4)
	if got != "aaé" {
		t.Fatalf("truncate = %q, want %q", got, "aaé")
	}
	if truncate("short", 10) != "short" {
		t.Fatal("short strings must pass through")
	}
}

func TestLoginRecordsAuditAndSession(t *testing.T) {
	a, attempt := newAuthWithAdmin(t)
	const ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36"

	// Behind a local proxy, the real address comes from the Cloudflare header.
	if rr := attempt("127.0.0.1:5000", ua, "95.169.12.233", "admin", "correct-horse"); rr.Code != http.StatusOK {
		t.Fatalf("login = %d, body=%s", rr.Code, rr.Body.String())
	}
	if rr := attempt("127.0.0.1:5000", ua, "203.0.113.50", "admin", "wrong-password"); rr.Code != http.StatusUnauthorized {
		t.Fatalf("bad login = %d, want 401", rr.Code)
	}
	if rr := attempt("127.0.0.1:5000", ua, "203.0.113.50", "nobody", "whatever"); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unknown user login = %d, want 401", rr.Code)
	}

	entries, err := a.store.ListAudit(context.Background(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("audit rows = %d, want 3: %+v", len(entries), entries)
	}
	// Newest first: unknown user, wrong password, success.
	unknown, wrong, ok := entries[0], entries[1], entries[2]
	if unknown.OK || unknown.Actor != "nobody" || unknown.Detail != "unknown user" || unknown.IP != "203.0.113.50" {
		t.Fatalf("unknown-user entry = %+v", unknown)
	}
	if wrong.OK || wrong.Actor != "admin" || wrong.Detail != "invalid password" {
		t.Fatalf("wrong-password entry = %+v", wrong)
	}
	if !ok.OK || ok.Action != ActionLogin || ok.Actor != "admin" || ok.IP != "95.169.12.233" || ok.UserAgent != ua {
		t.Fatalf("success entry = %+v", ok)
	}
	if ok.SessionID == "" {
		t.Fatal("successful login entry must carry the new session id")
	}

	// The session row remembers where it came from, and its public id matches
	// the audit entry, so the two can be correlated.
	sessions, err := a.ListSessions(context.Background())
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %+v, err %v", sessions, err)
	}
	if sessions[0].ID != ok.SessionID || sessions[0].IP != "95.169.12.233" || sessions[0].UserAgent != ua {
		t.Fatalf("session = %+v, audit session id %q", sessions[0], ok.SessionID)
	}
}

func TestLoginNotifierCalledOnSuccessOnly(t *testing.T) {
	a, attempt := newAuthWithAdmin(t)
	got := make(chan LoginEvent, 4)
	a.SetLoginNotifier(func(ev LoginEvent) { got <- ev })

	attempt("127.0.0.1:1", "ua-fail", "198.51.100.1", "admin", "wrong-password")
	select {
	case ev := <-got:
		t.Fatalf("failed login notified: %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}

	attempt("127.0.0.1:1", "Mozilla/5.0 (Windows NT 10.0) Chrome/157.0", "198.51.100.77", "admin", "correct-horse")
	select {
	case ev := <-got:
		if ev.Username != "admin" || ev.IP != "198.51.100.77" || ev.Action != ActionLogin {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("successful login did not notify")
	}
}

func TestLoginRateLimitIgnoresForgedClientHeader(t *testing.T) {
	_, attempt := newAuthWithAdmin(t)
	// Same TCP peer, a fresh forged address every time: the limiter must still
	// trip, because it keys on the peer rather than the header.
	var last int
	for i := 0; i < loginRateLimit+2; i++ {
		rr := attempt("203.0.113.9:1", "ua", "198.51.100."+string(rune('1'+i)), "admin", "wrong-password")
		last = rr.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("last attempt = %d, want 429", last)
	}
}

func TestSessionRevokeByIDAndOthers(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	m := newManager(t, s, time.Hour)

	t1, _, _ := m.Create(ctx, "admin", ClientInfo{IP: "1.1.1.1", UserAgent: "a"})
	t2, _, _ := m.Create(ctx, "admin", ClientInfo{IP: "2.2.2.2", UserAgent: "b"})
	t3, _, _ := m.Create(ctx, "admin", ClientInfo{IP: "3.3.3.3", UserAgent: "c"})

	if ok, err := m.RevokeID(ctx, "short"); err != nil || ok {
		t.Fatalf("revoke with malformed id = %v, %v; want not found", ok, err)
	}
	if ok, err := m.RevokeID(ctx, SessionID(t2)); err != nil || !ok {
		t.Fatalf("revoke t2 = %v, %v", ok, err)
	}
	// The cache must not keep a revoked session alive.
	if _, _, ok := m.Validate(ctx, t2); ok {
		t.Fatal("revoked session still validates")
	}

	n, err := m.RevokeOthers(ctx, SessionID(t1))
	if err != nil || n != 1 {
		t.Fatalf("revoke others = %d, %v; want 1", n, err)
	}
	if _, _, ok := m.Validate(ctx, t3); ok {
		t.Fatal("other session still validates")
	}
	if _, _, ok := m.Validate(ctx, t1); !ok {
		t.Fatal("the kept session was revoked")
	}
}

func TestFormatLoginNotice(t *testing.T) {
	title, msg := FormatLoginNotice(LoginEvent{
		Action: ActionLogin, Username: "admin", IP: "95.169.12.233",
		UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/157.0.0.0 Safari/537.36",
		At:        time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC),
	})
	if title != "argus: admin signed in" {
		t.Fatalf("title = %q", title)
	}
	for _, want := range []string{"Chrome 157 · macOS", "95.169.12.233", "2026-12-01 04:00:00 UTC", "Not you?"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q:\n%s", want, msg)
		}
	}

	title, msg = FormatLoginNotice(LoginEvent{Action: ActionSetup, Username: "root", At: time.Now()})
	if !strings.Contains(title, "first-run setup") || !strings.Contains(msg, "IP: unknown") {
		t.Fatalf("setup notice = %q / %q", title, msg)
	}
}

func TestNewLoginNotifierSwallowsDeliveryErrors(t *testing.T) {
	called := make(chan struct{}, 1)
	n := NewLoginNotifier(func(context.Context, string, string) error {
		called <- struct{}{}
		return errors.New("webhook down")
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	n(LoginEvent{Action: ActionLogin, Username: "admin", At: time.Now()}) // must not panic
	select {
	case <-called:
	default:
		t.Fatal("send was not called")
	}
}

func TestFormatLoginNoticePasswordChange(t *testing.T) {
	title, msg := FormatLoginNotice(LoginEvent{
		Action: ActionPasswordChange, Username: "admin", IP: "95.169.12.233",
		Detail: "2 other session(s) signed out", UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/157.0.0.0 Safari/537.36",
		At: time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC),
	})
	if title != "argus: admin changed the admin password" {
		t.Fatalf("title = %q", title)
	}
	for _, want := range []string{"changed the admin password", "2 other session(s) signed out", "95.169.12.233", "Not you?", "reset the password on the server"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q:\n%s", want, msg)
		}
	}
}
