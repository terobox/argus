package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/terobox/argus/server/storage"
)

type fakeProber struct {
	mu      sync.Mutex
	results []Result
	calls   int
}

func (f *fakeProber) Probe(_ context.Context, _ Target) Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.calls
	if i >= len(f.results) {
		i = len(f.results) - 1
	}
	f.calls++
	return f.results[i]
}

func (f *fakeProber) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type fakeNotifier struct {
	mu       sync.Mutex
	titles   []string
	messages []string
}

func (f *fakeNotifier) Notify(_ context.Context, title, message string, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.titles = append(f.titles, title)
	f.messages = append(f.messages, message)
	return nil
}

func (f *fakeNotifier) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.titles)
}

func (f *fakeNotifier) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.titles...)
}

func newTestStore(t *testing.T) *storage.Store {
	t.Helper()
	s, err := storage.Open(filepath.Join(t.TempDir(), "argus.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func testMonitor(name string) storage.Monitor {
	return storage.Monitor{
		Name: name, Kind: storage.MonitorKindHTTP, Target: "example.com",
		Scheme: "https", Path: "/", ExpectedStatus: 200,
		IntervalSeconds: 60, TimeoutSeconds: 5, Enabled: true,
		CreatedAt: 1, UpdatedAt: 1,
	}
}

func TestRunnerCheckNowTransitions(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	prober := &fakeProber{results: []Result{
		{OK: false, Kind: KindTimeout, Err: "timed out"},
		{OK: false, Kind: KindTimeout, Err: "timed out"},
		{OK: true, LatencyMS: 12, HasLatency: true, StatusCode: 200, HasStatus: true},
	}}
	notifier := &fakeNotifier{}

	var events []Event
	var evMu sync.Mutex
	publish := func(payload []byte) {
		var ev Event
		if err := json.Unmarshal(payload, &ev); err != nil {
			t.Errorf("decode event: %v", err)
			return
		}
		evMu.Lock()
		events = append(events, ev)
		evMu.Unlock()
	}

	r := NewRunner(store, slog.New(slog.NewTextHandler(io.Discard, nil)), prober,
		Config{FailureThreshold: 2, DefaultInterval: time.Minute, DefaultTimeout: time.Second},
		notifier, publish)

	id, err := store.CreateMonitor(ctx, testMonitor("edge"))
	if err != nil {
		t.Fatal(err)
	}

	// First failure: recorded, not down yet.
	m, res, err := r.CheckNow(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || m.Down || m.FailStreak != 1 || m.LastErrorKind != KindTimeout {
		t.Fatalf("after first failure: monitor=%+v res=%+v", m, res)
	}
	if notifier.count() != 0 {
		t.Fatal("notified before the threshold")
	}

	// Second failure crosses the threshold and opens an incident.
	m, _, err = r.CheckNow(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !m.Down || m.FailStreak != 2 || m.DownSince == 0 {
		t.Fatalf("after threshold: %+v", m)
	}
	if notifier.count() != 1 {
		t.Fatalf("notifications = %d, want 1", notifier.count())
	}

	// Success recovers.
	m, res, err = r.CheckNow(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || !m.LastOK || m.Down || m.FailStreak != 0 {
		t.Fatalf("after recovery: monitor=%+v res=%+v", m, res)
	}
	if notifier.count() != 2 {
		t.Fatalf("notifications = %d, want 2", notifier.count())
	}

	evMu.Lock()
	defer evMu.Unlock()
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3", len(events))
	}
	if events[0].Started || events[0].Down || events[0].MonitorID != id {
		t.Fatalf("event 0 = %+v", events[0])
	}
	if !events[1].Started || !events[1].Down || events[1].DownSince == 0 {
		t.Fatalf("event 1 = %+v", events[1])
	}
	if !events[2].Recovered || events[2].Down || !events[2].OK {
		t.Fatalf("event 2 = %+v", events[2])
	}

	// Removed monitors yield ErrNotFound.
	if err := store.DeleteMonitor(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.CheckNow(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestRunnerDefaultsAndTargetMapping(t *testing.T) {
	r := NewRunner(nil, nil, nil, Config{}, nil, nil)
	interval, timeout, threshold := r.Defaults()
	if interval != 60 || timeout != 5 || threshold != 3 {
		t.Fatalf("defaults = %d/%d/%d, want 60/5/3", interval, timeout, threshold)
	}

	m := storage.Monitor{
		Kind: storage.MonitorKindTCP, Target: "10.0.0.1", Port: 443,
		TimeoutSeconds: 3, ExpectedStatus: 200,
	}
	got := targetFrom(m, 5*time.Second)
	if got.Kind != storage.MonitorKindTCP || got.Host != "10.0.0.1" || got.Port != 443 {
		t.Fatalf("target = %+v", got)
	}
	if got.Timeout != 3*time.Second {
		t.Fatalf("timeout = %v, want 3s", got.Timeout)
	}

	noTimeout := m
	noTimeout.TimeoutSeconds = 0
	if got := targetFrom(noTimeout, 5*time.Second); got.Timeout != 5*time.Second {
		t.Fatalf("fallback timeout = %v, want 5s", got.Timeout)
	}
}

// TestRunnerReminderBackoff drives a monitor through one down episode and
// verifies the reminder gaps double up to the configured cap, then reset after
// recovery.
func TestRunnerReminderBackoff(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	fail := Result{OK: false, Kind: KindTimeout, Err: "timed out"}
	ok := Result{OK: true, LatencyMS: 3, HasLatency: true, StatusCode: 200, HasStatus: true}
	prober := &fakeProber{results: []Result{
		fail, fail, fail, fail, fail, fail, fail, // down + three reminders
		ok,   // recovery
		fail, // a new episode starts immediately
	}}
	notifier := &fakeNotifier{}
	r := NewRunner(store, slog.New(slog.NewTextHandler(io.Discard, nil)), prober,
		Config{
			FailureThreshold:  1,
			DefaultInterval:   time.Minute,
			DefaultTimeout:    time.Second,
			NotifyCooldown:    10 * time.Second,
			NotifyCooldownMax: 30 * time.Second,
		}, notifier, nil)

	t0 := time.Unix(1_700_000_000, 0)
	current := t0
	r.now = func() time.Time { return current }

	id, err := store.CreateMonitor(ctx, testMonitor("edge"))
	if err != nil {
		t.Fatal(err)
	}
	check := func(at time.Time) {
		t.Helper()
		current = at
		if _, _, err := r.CheckNow(ctx, id); err != nil {
			t.Fatalf("check at %v: %v", at, err)
		}
	}

	check(t0) // initial DOWN
	if got := notifier.snapshot(); len(got) != 1 || got[0] != "edge is DOWN" {
		t.Fatalf("after threshold: %v", got)
	}

	check(t0.Add(5 * time.Second)) // 5s < 10s
	if n := notifier.count(); n != 1 {
		t.Fatalf("before first reminder: %d notifications, want 1", n)
	}

	check(t0.Add(10 * time.Second)) // first reminder
	if got := notifier.snapshot(); len(got) != 2 || got[1] != "edge is STILL DOWN" {
		t.Fatalf("first reminder: %v", got)
	}

	check(t0.Add(25 * time.Second)) // 15s < 20s
	if n := notifier.count(); n != 2 {
		t.Fatalf("before the doubling gap: %d notifications, want 2", n)
	}

	check(t0.Add(30 * time.Second)) // second reminder
	if n := notifier.count(); n != 3 {
		t.Fatalf("second reminder: %d notifications, want 3", n)
	}

	check(t0.Add(59 * time.Second)) // 29s < 30s cap
	if n := notifier.count(); n != 3 {
		t.Fatalf("before the capped gap: %d notifications, want 3", n)
	}

	check(t0.Add(60 * time.Second)) // third reminder at the cap
	if n := notifier.count(); n != 4 {
		t.Fatalf("third reminder: %d notifications, want 4", n)
	}

	check(t0.Add(61 * time.Second)) // recovery
	if got := notifier.snapshot(); len(got) != 5 || got[4] != "edge is UP" {
		t.Fatalf("recovery: %v", got)
	}

	check(t0.Add(62 * time.Second)) // new episode: immediate alert again
	if got := notifier.snapshot(); len(got) != 6 || got[5] != "edge is DOWN" {
		t.Fatalf("second episode: %v", got)
	}
}

// TestRunnerReminderAnchorsAtDownSince covers a restart while a monitor is
// already down: the first check anchors the schedule at the persisted
// down_since, so it neither spams nor restarts the doubling from zero.
func TestRunnerReminderAnchorsAtDownSince(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)
	fail := Result{OK: false, Kind: KindTimeout, Err: "timed out"}
	t0 := time.Unix(1_700_000_000, 0)

	first := &fakeNotifier{}
	r1 := NewRunner(store, slog.New(slog.NewTextHandler(io.Discard, nil)),
		&fakeProber{results: []Result{fail}},
		Config{FailureThreshold: 1, NotifyCooldown: 10 * time.Second, NotifyCooldownMax: 30 * time.Second},
		first, nil)
	r1.now = func() time.Time { return t0 }
	id, err := store.CreateMonitor(ctx, testMonitor("edge"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r1.CheckNow(ctx, id); err != nil {
		t.Fatal(err)
	}
	if first.count() != 1 {
		t.Fatalf("initial down: %d notifications, want 1", first.count())
	}

	// Restart 5s in: still inside the first 10s gap, so no reminder.
	second := &fakeNotifier{}
	r2 := NewRunner(store, slog.New(slog.NewTextHandler(io.Discard, nil)),
		&fakeProber{results: []Result{fail}},
		Config{FailureThreshold: 1, NotifyCooldown: 10 * time.Second, NotifyCooldownMax: 30 * time.Second},
		second, nil)
	r2.now = func() time.Time { return t0.Add(5 * time.Second) }
	if _, _, err := r2.CheckNow(ctx, id); err != nil {
		t.Fatal(err)
	}
	if second.count() != 0 {
		t.Fatalf("restart before the gap: %d notifications, want 0", second.count())
	}

	// Another restart at 11s: the gap has elapsed relative to down_since, so one
	// catch-up reminder is sent.
	third := &fakeNotifier{}
	r3 := NewRunner(store, slog.New(slog.NewTextHandler(io.Discard, nil)),
		&fakeProber{results: []Result{fail}},
		Config{FailureThreshold: 1, NotifyCooldown: 10 * time.Second, NotifyCooldownMax: 30 * time.Second},
		third, nil)
	r3.now = func() time.Time { return t0.Add(11 * time.Second) }
	if _, _, err := r3.CheckNow(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := third.snapshot(); len(got) != 1 || got[0] != "edge is STILL DOWN" {
		t.Fatalf("catch-up reminder: %v", got)
	}
}

func TestRunnerSchedulesProbes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	store := newTestStore(t)
	prober := &fakeProber{results: []Result{{OK: true, LatencyMS: 2, HasLatency: true}}}
	events := make(chan Event, 4)
	r := NewRunner(store, slog.New(slog.NewTextHandler(io.Discard, nil)), prober,
		Config{DefaultInterval: time.Minute, DefaultTimeout: time.Second, FailureThreshold: 1},
		nil, func(payload []byte) {
			var ev Event
			if err := json.Unmarshal(payload, &ev); err == nil {
				select {
				case events <- ev:
				default:
				}
			}
		})

	m := testMonitor("scheduled")
	m.IntervalSeconds = 1
	id, err := store.CreateMonitor(ctx, m)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		r.Run(ctx)
		close(done)
	}()

	select {
	case ev := <-events:
		if ev.MonitorID != id || !ev.OK {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler did not probe within 5s")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop after cancel")
	}

	got, _, err := store.GetMonitor(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !got.LastOK || got.LastChecked == 0 {
		t.Fatalf("result not persisted: %+v", got)
	}
}
