package alert

import (
	"testing"
	"time"
)

func TestBackoffDelay(t *testing.T) {
	b := Backoff{Base: time.Minute, Max: 6 * time.Minute}
	want := []time.Duration{
		time.Minute,     // first reminder
		2 * time.Minute, // second
		4 * time.Minute, // third
		6 * time.Minute, // capped
		6 * time.Minute,
	}
	for i, w := range want {
		if got := b.Delay(i); got != w {
			t.Errorf("Delay(%d) = %v, want %v", i, got, w)
		}
	}
	// A huge counter must not overflow; it simply stays at the cap.
	if got := b.Delay(1 << 20); got != 6*time.Minute {
		t.Errorf("Delay(large) = %v, want %v", got, 6*time.Minute)
	}
}

func TestBackoffSanitized(t *testing.T) {
	if got := (Backoff{}).Sanitized(); got != (Backoff{}) {
		t.Fatalf("zero backoff sanitized to %+v", got)
	}
	if got := (Backoff{Base: time.Minute, Max: 10 * time.Second}).Sanitized(); got.Max != time.Minute {
		t.Fatalf("max below base = %v, want %v", got.Max, time.Minute)
	}
	if got := (Backoff{Base: -time.Second, Max: time.Hour}).Delay(3); got != 0 {
		t.Fatalf("negative base Delay = %v, want 0", got)
	}
}
