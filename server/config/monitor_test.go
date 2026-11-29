package config

import (
	"testing"
	"time"
)

func TestMonitorDefaults(t *testing.T) {
	m := defaultMonitor()
	if !m.Enabled {
		t.Error("monitor should be enabled by default")
	}
	if m.DefaultInterval.D() != time.Minute {
		t.Errorf("default_interval = %v, want 1m", m.DefaultInterval.D())
	}
	if m.DefaultTimeout.D() != 5*time.Second {
		t.Errorf("default_timeout = %v, want 5s", m.DefaultTimeout.D())
	}
	if m.FailureThreshold != 3 {
		t.Errorf("failure_threshold = %d, want 3", m.FailureThreshold)
	}
	if m.MaxConcurrency != 8 {
		t.Errorf("max_concurrency = %d, want 8", m.MaxConcurrency)
	}
	if m.Retention.D() != 30*24*time.Hour {
		t.Errorf("retention = %v, want 720h", m.Retention.D())
	}
	if m.Notify {
		t.Error("notify should be off by default")
	}
	if m.NotifyCooldown.D() != time.Hour {
		t.Errorf("notify_cooldown = %v, want 1h", m.NotifyCooldown.D())
	}
	if m.NotifyCooldownMax.D() != 6*time.Hour {
		t.Errorf("notify_cooldown_max = %v, want 6h", m.NotifyCooldownMax.D())
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
}

func TestMonitorValidate(t *testing.T) {
	tests := []struct {
		name  string
		patch func(*MonitorConfig)
	}{
		{"interval", func(m *MonitorConfig) { m.DefaultInterval = 0 }},
		{"timeout", func(m *MonitorConfig) { m.DefaultTimeout = 0 }},
		{"timeout vs interval", func(m *MonitorConfig) {
			m.DefaultInterval = Duration(5 * time.Second)
			m.DefaultTimeout = Duration(5 * time.Second)
		}},
		{"threshold", func(m *MonitorConfig) { m.FailureThreshold = 0 }},
		{"concurrency", func(m *MonitorConfig) { m.MaxConcurrency = 0 }},
		{"retention", func(m *MonitorConfig) { m.Retention = 0 }},
		{"zero notify cooldown", func(m *MonitorConfig) { m.NotifyCooldown = 0 }},
		{"zero notify cooldown max", func(m *MonitorConfig) { m.NotifyCooldownMax = 0 }},
		{"notify cooldown max below cooldown", func(m *MonitorConfig) {
			m.NotifyCooldown = Duration(time.Hour)
			m.NotifyCooldownMax = Duration(time.Minute)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := defaultMonitor()
			tt.patch(&m)
			if err := m.Validate(); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestLoadServerMonitorSection(t *testing.T) {
	path := writeConfig(t, `
monitor:
  enabled: true
  default_interval: 30s
  default_timeout: 4s
  failure_threshold: 5
  max_concurrency: 4
  retention: 168h
  notify: true
  notify_cooldown: 10m
  notify_cooldown_max: 2h
`)
	cfg, err := LoadServer(path)
	if err != nil {
		t.Fatalf("LoadServer: %v", err)
	}
	if cfg.Monitor.DefaultInterval.D() != 30*time.Second ||
		cfg.Monitor.DefaultTimeout.D() != 4*time.Second ||
		cfg.Monitor.FailureThreshold != 5 ||
		cfg.Monitor.MaxConcurrency != 4 ||
		cfg.Monitor.Retention.D() != 168*time.Hour ||
		!cfg.Monitor.Notify ||
		cfg.Monitor.NotifyCooldown.D() != 10*time.Minute ||
		cfg.Monitor.NotifyCooldownMax.D() != 2*time.Hour {
		t.Fatalf("monitor section not applied: %+v", cfg.Monitor)
	}
}

func TestLoadServerRejectsBadMonitor(t *testing.T) {
	path := writeConfig(t, "monitor:\n  failure_threshold: 0\n")
	if _, err := LoadServer(path); err == nil {
		t.Fatal("expected validation error")
	}
}
