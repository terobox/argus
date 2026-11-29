package alert

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDiscordNotify(t *testing.T) {
	var (
		method      string
		contentType string
		payload     discordPayload
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		contentType = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := NewDiscord(srv.URL).Notify(context.Background(), "web-01: offline", "it is down", PriorityHigh); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if method != http.MethodPost {
		t.Errorf("method = %q, want POST", method)
	}
	if contentType != "application/json" {
		t.Errorf("content-type = %q", contentType)
	}
	if payload.Username != "argus" {
		t.Errorf("username = %q", payload.Username)
	}
	if len(payload.Embeds) != 1 {
		t.Fatalf("embeds = %d, want 1", len(payload.Embeds))
	}
	embed := payload.Embeds[0]
	if embed.Title != "web-01: offline" || embed.Description != "it is down" {
		t.Errorf("embed = %+v", embed)
	}
	if embed.Color != 0xE74C3C {
		t.Errorf("high priority colour = %#x, want red", embed.Color)
	}
	if _, err := time.Parse(time.RFC3339, embed.Timestamp); err != nil {
		t.Errorf("timestamp %q: %v", embed.Timestamp, err)
	}
	if embed.Footer.Text != "argus" {
		t.Errorf("footer = %q", embed.Footer.Text)
	}
	if payload.AllowedMentions.Parse == nil || len(payload.AllowedMentions.Parse) != 0 {
		t.Errorf("allowed_mentions.parse = %v, want empty non-nil", payload.AllowedMentions.Parse)
	}
}

func TestDiscordRecoveryColour(t *testing.T) {
	var payload discordPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&payload)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := NewDiscord(srv.URL).Notify(context.Background(), "web-01: up", "recovered", PriorityNormal); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if payload.Embeds[0].Color != 0x2ECC71 {
		t.Errorf("normal priority colour = %#x, want green", payload.Embeds[0].Color)
	}
}

func TestDiscordRateLimitRetry(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"retry_after":0.01}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	if err := NewDiscord(srv.URL).Notify(context.Background(), "t", "m", PriorityHigh); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
}

func TestDiscordNon2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	if err := NewDiscord(srv.URL).Notify(context.Background(), "t", "m", PriorityHigh); err == nil {
		t.Fatal("expected error for non-2xx response")
	}
}

func TestDiscordTruncatesLongFields(t *testing.T) {
	if got := utf8.RuneCountInString(truncateRunes(string(make([]rune, 300)), discordTitleLimit)); got > discordTitleLimit {
		t.Fatalf("title runes = %d, want <= %d", got, discordTitleLimit)
	}
	if got := truncateRunes("abcdef", 4); got != "abc…" {
		t.Fatalf("truncateRunes = %q, want %q", got, "abc…")
	}
	if got := truncateRunes("abc", 4); got != "abc" {
		t.Fatalf("short string changed to %q", got)
	}
}
