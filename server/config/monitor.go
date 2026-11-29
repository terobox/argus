package config

import (
	"fmt"
	"time"
)

// MonitorConfig holds the defaults and limits for the external availability
// probes (IP/domain checks). The monitor entries themselves live in the database
// and are managed from the dashboard; this section only configures the runner.
type MonitorConfig struct {
	Enabled          bool     `yaml:"enabled"`
	DefaultInterval  Duration `yaml:"default_interval"`
	DefaultTimeout   Duration `yaml:"default_timeout"`
	FailureThreshold int      `yaml:"failure_threshold"`
	MaxConcurrency   int      `yaml:"max_concurrency"`
	Retention        Duration `yaml:"retention"`
	Notify           bool     `yaml:"notify"`
	// While a monitor stays down, reminders follow an exponential backoff:
	// notify_cooldown, 2*notify_cooldown, ..., capped at
	// notify_cooldown_max. Recovery is always notified immediately.
	NotifyCooldown    Duration `yaml:"notify_cooldown"`
	NotifyCooldownMax Duration `yaml:"notify_cooldown_max"`
}

// defaultMonitor returns the probe defaults applied when the config file omits
// the monitor section.
func defaultMonitor() MonitorConfig {
	return MonitorConfig{
		Enabled:           true,
		DefaultInterval:   Duration(60 * time.Second),
		DefaultTimeout:    Duration(5 * time.Second),
		FailureThreshold:  3,
		MaxConcurrency:    8,
		Retention:         Duration(30 * 24 * time.Hour),
		Notify:            false,
		NotifyCooldown:    Duration(time.Hour),
		NotifyCooldownMax: Duration(6 * time.Hour),
	}
}

// Validate reports the first problem found in m.
func (m MonitorConfig) Validate() error {
	if m.DefaultInterval.D() <= 0 {
		return fmt.Errorf("monitor.default_interval must be > 0")
	}
	if m.DefaultTimeout.D() <= 0 {
		return fmt.Errorf("monitor.default_timeout must be > 0")
	}
	if m.DefaultTimeout.D() >= m.DefaultInterval.D() {
		return fmt.Errorf("monitor.default_timeout must be less than monitor.default_interval")
	}
	if m.FailureThreshold < 1 {
		return fmt.Errorf("monitor.failure_threshold must be >= 1")
	}
	if m.MaxConcurrency < 1 {
		return fmt.Errorf("monitor.max_concurrency must be >= 1")
	}
	if m.Retention.D() <= 0 {
		return fmt.Errorf("monitor.retention must be > 0")
	}
	if m.NotifyCooldown.D() <= 0 {
		return fmt.Errorf("monitor.notify_cooldown must be > 0")
	}
	if m.NotifyCooldownMax.D() <= 0 {
		return fmt.Errorf("monitor.notify_cooldown_max must be > 0")
	}
	if m.NotifyCooldownMax.D() < m.NotifyCooldown.D() {
		return fmt.Errorf("monitor.notify_cooldown_max must be >= monitor.notify_cooldown")
	}
	return nil
}
