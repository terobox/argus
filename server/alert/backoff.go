package alert

import "time"

// Backoff turns a base interval into an exponential reminder schedule for a
// condition that stays firing: base, 2*base, 4*base, ... capped at Max. It only
// answers "how long to wait before the next reminder"; callers own the per-key
// counter and reset it when the condition recovers, so the schedule is anchored
// at the last notification rather than at a wall-clock boundary.
type Backoff struct {
	Base time.Duration
	Max  time.Duration
}

// Sanitized returns b with unusable values fixed up: a non-positive base means
// there is no reminder schedule, and a max below the base is raised to the base
// so the delay can never shrink.
func (b Backoff) Sanitized() Backoff {
	if b.Base <= 0 {
		return Backoff{}
	}
	if b.Max <= 0 || b.Max < b.Base {
		b.Max = b.Base
	}
	return b
}

// Delay returns the wait before reminder number reminders, where 0 is the first
// reminder after the initial alert. The cap is applied before doubling so a
// large counter (for example after a long outage or after loading persisted
// state) can never overflow time.Duration.
func (b Backoff) Delay(reminders int) time.Duration {
	b = b.Sanitized()
	if b.Base <= 0 {
		return 0
	}
	d := b.Base
	for i := 0; i < reminders; i++ {
		if d > b.Max/2 {
			return b.Max
		}
		d *= 2
	}
	if d > b.Max {
		d = b.Max
	}
	return d
}
