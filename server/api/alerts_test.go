package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/terobox/argus/pkg/protocol"
)

// recordingNotifier captures test messages sent through the API.
type recordingNotifier struct {
	mu     sync.Mutex
	titles []string
	err    error
}

func (r *recordingNotifier) Notify(_ context.Context, title, _ string, _ int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.titles = append(r.titles, title)
	return nil
}

func (r *recordingNotifier) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.titles...)
}

func TestTestNotificationRoute(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	sender := &recordingNotifier{}
	srv.SetNotifier(sender)
	h := srv.Handler()
	cookie, csrf := login(t, h, "admin", "secret")

	// Unauthenticated and CSRF-less calls are refused before any message is sent.
	rr := doJSON(t, h, http.MethodPost, protocol.AlertTestPath, "", csrf, nil)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("without session = %d, want 401", rr.Code)
	}
	rr = doJSON(t, h, http.MethodPost, protocol.AlertTestPath, cookie, "", nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("without csrf = %d, want 403", rr.Code)
	}
	if got := sender.snapshot(); len(got) != 0 {
		t.Fatalf("refused requests sent %v, want none", got)
	}

	rr = doJSON(t, h, http.MethodPost, protocol.AlertTestPath, cookie, csrf, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("test notification = %d, body=%s", rr.Code, rr.Body.String())
	}
	if body := rr.Body.String(); !strings.Contains(body, `"sent":true`) {
		t.Fatalf("body = %q, want sent=true", body)
	}
	got := sender.snapshot()
	if len(got) != 1 || got[0] != "argus: test notification" {
		t.Fatalf("sent = %v, want one test notification", got)
	}
}

func TestTestNotificationRouteUnconfigured(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()
	cookie, csrf := login(t, h, "admin", "secret")

	rr := doJSON(t, h, http.MethodPost, protocol.AlertTestPath, cookie, csrf, nil)
	if rr.Code != http.StatusConflict {
		t.Fatalf("no channel = %d, want 409; body=%s", rr.Code, rr.Body.String())
	}
	if body := rr.Body.String(); !strings.Contains(body, "no notification channel") {
		t.Fatalf("body = %q, want an explanation", body)
	}
}

func TestTestNotificationRouteDeliveryFailure(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	srv.SetNotifier(&recordingNotifier{err: errors.New("discord webhook returned 404 Not Found")})
	h := srv.Handler()
	cookie, csrf := login(t, h, "admin", "secret")

	rr := doJSON(t, h, http.MethodPost, protocol.AlertTestPath, cookie, csrf, nil)
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("delivery failure = %d, want 502", rr.Code)
	}
	if body := rr.Body.String(); !strings.Contains(body, "404 Not Found") {
		t.Fatalf("body = %q, want the channel error", body)
	}
}
