package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"
)

// Discord webhook limits (https://discord.com/developers/docs/resources/webhook).
// Exceeding them makes Discord reject the whole message, so every user-supplied
// string is truncated before it is sent.
const (
	discordTitleLimit = 256
	discordDescLimit  = 4096
	discordMaxRetries = 2
	discordMaxWait    = 5 * time.Second
)

// Discord posts notifications to a Discord channel webhook such as
// https://discord.com/api/webhooks/<id>/<token>. It implements Sender, so it can
// be used alone or together with the ntfy Dispatcher via Multi.
type Discord struct {
	url    string
	client *http.Client
	now    func() time.Time
}

// NewDiscord returns a Discord sender for url. The URL is validated by the
// config loader; an empty URL simply fails at send time.
func NewDiscord(url string) *Discord {
	return &Discord{
		url:    url,
		client: &http.Client{Timeout: 10 * time.Second},
		now:    time.Now,
	}
}

type discordFooter struct {
	Text string `json:"text"`
}

type discordEmbed struct {
	Title       string        `json:"title"`
	Description string        `json:"description"`
	Color       int           `json:"color"`
	Timestamp   string        `json:"timestamp"`
	Footer      discordFooter `json:"footer"`
}

// discordAllowedMentions disables every mention. Monitor names and hostnames are
// user-controlled, so without this a name containing "@everyone" could ping a
// whole server from an alert.
type discordAllowedMentions struct {
	Parse []string `json:"parse"`
}

type discordPayload struct {
	Username        string                 `json:"username"`
	Embeds          []discordEmbed         `json:"embeds"`
	AllowedMentions discordAllowedMentions `json:"allowed_mentions"`
}

// Notify sends one embed: the title carries the alert, the description carries
// the details, and the colour encodes severity (red for alerts, green for
// recovery). The timestamp and footer make repeated messages easy to order.
func (d *Discord) Notify(ctx context.Context, title, message string, priority int) error {
	payload := discordPayload{
		Username: "argus",
		Embeds: []discordEmbed{{
			Title:       truncateRunes(title, discordTitleLimit),
			Description: truncateRunes(message, discordDescLimit),
			Color:       discordColor(priority),
			Timestamp:   d.now().UTC().Format(time.RFC3339),
			Footer:      discordFooter{Text: "argus"},
		}},
		AllowedMentions: discordAllowedMentions{Parse: []string{}},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("alert: marshal discord payload: %w", err)
	}
	return d.post(ctx, body)
}

// post sends body, honouring Discord's 429 rate limit. The retry wait is capped
// so a rate-limited channel cannot stall the dispatcher for long; after the
// retries are exhausted the error is returned and evaluation carries on.
func (d *Discord) post(ctx context.Context, body []byte) error {
	var lastErr error
	for attempt := 0; attempt <= discordMaxRetries; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("alert: build discord request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := d.client.Do(req)
		if err != nil {
			return fmt.Errorf("alert: post discord webhook: %s", redactURL(err, d.url))
		}

		if resp.StatusCode == http.StatusTooManyRequests {
			wait := discordRetryAfter(resp)
			io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			resp.Body.Close()
			if wait > discordMaxWait {
				wait = discordMaxWait
			}
			if wait <= 0 {
				wait = 250 * time.Millisecond
			}
			lastErr = fmt.Errorf("alert: discord rate limited")
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			continue
		}

		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("alert: discord webhook returned %s", resp.Status)
		}
		return nil
	}
	return lastErr
}

// discordRetryAfter reads the rate-limit delay from the response. Discord sends
// a JSON body with a fractional "retry_after" and, on most endpoints, the
// Retry-After header; either is accepted.
func discordRetryAfter(resp *http.Response) time.Duration {
	if v := resp.Header.Get("Retry-After"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			return time.Duration(f * float64(time.Second))
		}
	}
	var rr struct {
		RetryAfter float64 `json:"retry_after"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err := json.Unmarshal(b, &rr); err == nil && rr.RetryAfter > 0 {
		return time.Duration(rr.RetryAfter * float64(time.Second))
	}
	return 0
}

// discordColor maps the shared priority levels onto embed colours: firing
// alerts are red, recoveries (sent at PriorityNormal) are green, and anything
// else is neutral grey.
func discordColor(priority int) int {
	switch {
	case priority >= PriorityHigh:
		return 0xE74C3C // red
	case priority >= PriorityNormal:
		return 0x2ECC71 // green
	default:
		return 0x95A5A6 // grey
	}
}

// truncateRunes shortens s to at most max runes, appending an ellipsis when it
// had to cut. Runes rather than bytes keep multi-byte monitor names intact.
func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max-1]) + "…"
}
