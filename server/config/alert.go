package config

import (
	"fmt"
	"net/url"
	"time"
)

// AlertConfig is the server's alerting configuration. Offline detection and the
// resource thresholds are evaluated on the server's job interval; notifications
// go to every configured channel (ntfy and/or Discord). While a rule keeps
// firing, reminders follow an exponential backoff: cooldown, 2*cooldown, ...,
// capped at cooldown_max.
type AlertConfig struct {
	Enabled           bool     `yaml:"enabled"`
	WebhookURL        string   `yaml:"webhook_url"`
	DiscordWebhookURL string   `yaml:"discord_webhook_url"`
	OfflineAfter      Duration `yaml:"offline_after"`
	Sustain           Duration `yaml:"sustain"`
	CPUThreshold      float64  `yaml:"cpu_threshold"`
	MemThreshold      float64  `yaml:"mem_threshold"`
	DiskThreshold     float64  `yaml:"disk_threshold"`
	Cooldown          Duration `yaml:"cooldown"`
	CooldownMax       Duration `yaml:"cooldown_max"`
}

// defaultAlert returns the alerting defaults applied when the config file omits
// the alert section.
func defaultAlert() AlertConfig {
	return AlertConfig{
		OfflineAfter:  Duration(time.Minute),
		Sustain:       Duration(5 * time.Minute),
		CPUThreshold:  90,
		MemThreshold:  90,
		DiskThreshold: 90,
		Cooldown:      Duration(time.Hour),
		CooldownMax:   Duration(6 * time.Hour),
	}
}

// Validate reports the first problem found in a.
func (a AlertConfig) Validate() error {
	if a.OfflineAfter.D() <= 0 {
		return fmt.Errorf("alert.offline_after must be > 0")
	}
	if a.Sustain.D() <= 0 {
		return fmt.Errorf("alert.sustain must be > 0")
	}
	if a.Cooldown.D() <= 0 {
		return fmt.Errorf("alert.cooldown must be > 0")
	}
	if a.CooldownMax.D() <= 0 {
		return fmt.Errorf("alert.cooldown_max must be > 0")
	}
	if a.CooldownMax.D() < a.Cooldown.D() {
		return fmt.Errorf("alert.cooldown_max must be >= alert.cooldown")
	}
	for _, t := range []struct {
		name  string
		value float64
	}{
		{"cpu_threshold", a.CPUThreshold},
		{"mem_threshold", a.MemThreshold},
		{"disk_threshold", a.DiskThreshold},
	} {
		if t.value < 0 || t.value > 100 {
			return fmt.Errorf("alert.%s must be within [0, 100], got %v", t.name, t.value)
		}
	}
	if a.Enabled && a.WebhookURL == "" && a.DiscordWebhookURL == "" {
		return fmt.Errorf("alert.webhook_url or alert.discord_webhook_url is required when alert.enabled is true")
	}
	if err := validateWebhookURL("webhook_url", a.WebhookURL); err != nil {
		return err
	}
	if err := validateWebhookURL("discord_webhook_url", a.DiscordWebhookURL); err != nil {
		return err
	}
	return nil
}

// validateWebhookURL accepts an empty URL (channel disabled) or an absolute
// http(s) URL. It catches the common copy-paste mistakes early instead of
// failing on every notification at runtime.
func validateWebhookURL(name, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("alert.%s must be an absolute http(s) URL, got %q", name, raw)
	}
	return nil
}
