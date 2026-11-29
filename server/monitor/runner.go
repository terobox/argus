package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/terobox/argus/server/alert"
	"github.com/terobox/argus/server/storage"
)

// ErrNotFound is returned by CheckNow when the monitor no longer exists.
var ErrNotFound = errors.New("monitor not found")

// Config is the runner's runtime configuration, assembled from the server's
// [monitor] config section.
type Config struct {
	DefaultInterval  time.Duration
	DefaultTimeout   time.Duration
	FailureThreshold int
	MaxConcurrency   int
	Retention        time.Duration
	// While a monitor stays down, reminders grow from NotifyCooldown up to
	// NotifyCooldownMax; recovery is always notified immediately.
	NotifyCooldown    time.Duration
	NotifyCooldownMax time.Duration
}

func (c Config) sanitized() Config {
	if c.DefaultInterval <= 0 {
		c.DefaultInterval = 60 * time.Second
	}
	if c.DefaultTimeout <= 0 {
		c.DefaultTimeout = 5 * time.Second
	}
	if c.FailureThreshold < 1 {
		c.FailureThreshold = 3
	}
	if c.MaxConcurrency < 1 {
		c.MaxConcurrency = 8
	}
	if c.Retention <= 0 {
		c.Retention = 30 * 24 * time.Hour
	}
	if c.NotifyCooldown <= 0 {
		c.NotifyCooldown = time.Hour
	}
	if c.NotifyCooldownMax < c.NotifyCooldown {
		c.NotifyCooldownMax = 6 * time.Hour
		if c.NotifyCooldownMax < c.NotifyCooldown {
			c.NotifyCooldownMax = c.NotifyCooldown
		}
	}
	return c
}

// Notifier delivers down/recovery notifications. It matches alert.Dispatcher's
// method set, so the server reuses its existing ntfy webhook.
type Notifier interface {
	Notify(ctx context.Context, title, message string, priority int) error
}

// Event is the SSE payload published after every probe. The dashboard merges it
// into its monitor list by id.
type Event struct {
	MonitorID  int64  `json:"monitor_id"`
	TS         int64  `json:"ts"`
	OK         bool   `json:"ok"`
	LatencyMS  *int64 `json:"latency_ms,omitempty"`
	StatusCode *int   `json:"status_code,omitempty"`
	ErrorKind  string `json:"error_kind,omitempty"`
	Error      string `json:"error,omitempty"`
	FailStreak int    `json:"fail_streak"`
	Down       bool   `json:"down"`
	DownSince  int64  `json:"down_since,omitempty"`
	Started    bool   `json:"started,omitempty"`
	Recovered  bool   `json:"recovered,omitempty"`
}

// Runner schedules monitors and persists their results. It is deliberately a
// separate module from the agent ingest path: probes run on their own goroutines
// under a concurrency cap and never touch sample storage.
type Runner struct {
	store   *storage.Store
	logger  *slog.Logger
	prober  Prober
	cfg     Config
	notify  Notifier
	publish func([]byte)

	reloadCh chan struct{}

	mu          sync.Mutex
	monitors    map[int64]storage.Monitor
	nextDue     map[int64]time.Time
	running     map[int64]bool
	locks       map[int64]*sync.Mutex
	notifyState map[int64]*monitorNotifyState

	// now is injectable for deterministic reminder tests; production uses
	// time.Now.
	now func() time.Time

	wg sync.WaitGroup
}

// monitorNotifyState tracks the reminder backoff for one monitor while it is
// down. It is intentionally in-memory: a restart re-derives the anchor from the
// persisted down_since time, which sends at most one catch-up reminder and never
// resets the episode.
type monitorNotifyState struct {
	lastSent  int64
	reminders int
}

// NewRunner returns a Runner. prober, store and logger must be non-nil; notify
// may be nil to disable notifications; publish may be nil in tests.
func NewRunner(store *storage.Store, logger *slog.Logger, prober Prober, cfg Config, notify Notifier, publish func([]byte)) *Runner {
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{
		store:       store,
		logger:      logger,
		prober:      prober,
		cfg:         cfg.sanitized(),
		notify:      notify,
		publish:     publish,
		reloadCh:    make(chan struct{}, 1),
		monitors:    make(map[int64]storage.Monitor),
		nextDue:     make(map[int64]time.Time),
		running:     make(map[int64]bool),
		locks:       make(map[int64]*sync.Mutex),
		notifyState: make(map[int64]*monitorNotifyState),
		now:         time.Now,
	}
}

// Defaults exposes the configured defaults to the admin API, which fills in
// omitted fields on create.
func (r *Runner) Defaults() (intervalSeconds, timeoutSeconds, threshold int) {
	return int(r.cfg.DefaultInterval / time.Second), int(r.cfg.DefaultTimeout / time.Second), r.cfg.FailureThreshold
}

// Reload asks the scheduler to re-read the monitor list. It is non-blocking and
// coalesces bursts, so it is safe to call from every admin mutation.
func (r *Runner) Reload() {
	select {
	case r.reloadCh <- struct{}{}:
	default:
	}
}

// Run schedules and probes monitors until ctx is cancelled. Call once from main.
func (r *Runner) Run(ctx context.Context) {
	r.loadMonitors(ctx)
	r.retain(ctx, time.Now())

	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	lastReload := time.Now()
	lastRetain := time.Now()

	for {
		select {
		case <-ctx.Done():
			r.wg.Wait()
			return
		case <-r.reloadCh:
			r.loadMonitors(ctx)
			lastReload = time.Now()
		case now := <-tick.C:
			// A periodic reload is a safety net for a dropped Reload signal.
			if now.Sub(lastReload) >= time.Minute {
				r.loadMonitors(ctx)
				lastReload = now
			}
			r.schedule(ctx, now)
			if now.Sub(lastRetain) >= time.Hour {
				r.retain(ctx, now)
				lastRetain = now
			}
		}
	}
}

// CheckNow probes one monitor immediately and records the result. It returns the
// refreshed monitor and the raw outcome, so the admin API can answer the request
// without waiting for an SSE round-trip.
func (r *Runner) CheckNow(ctx context.Context, id int64) (storage.Monitor, Result, error) {
	m, ok, err := r.store.GetMonitor(ctx, id)
	if err != nil {
		return storage.Monitor{}, Result{}, err
	}
	if !ok {
		return storage.Monitor{}, Result{}, ErrNotFound
	}

	timeout := r.targetTimeout(m)
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	l := r.monitorLock(id)
	l.Lock()
	res := r.prober.Probe(pctx, targetFrom(m, r.cfg.DefaultTimeout))
	r.record(ctx, m, res)
	l.Unlock()

	updated, ok, err := r.store.GetMonitor(ctx, id)
	if err != nil {
		return storage.Monitor{}, Result{}, err
	}
	if !ok {
		return storage.Monitor{}, res, ErrNotFound
	}
	return updated, res, nil
}

func (r *Runner) loadMonitors(ctx context.Context) {
	list, err := r.store.ListMonitors(ctx)
	if err != nil {
		r.logger.Error("monitor: list", "err", err)
		return
	}
	now := time.Now()

	r.mu.Lock()
	defer r.mu.Unlock()
	next := make(map[int64]storage.Monitor, len(list))
	due := make(map[int64]time.Time, len(list))
	for _, m := range list {
		next[m.ID] = m
		if t, ok := r.nextDue[m.ID]; ok {
			due[m.ID] = t
		} else {
			due[m.ID] = now
		}
	}
	r.monitors = next
	r.nextDue = due
	// Drop reminder state for monitors that were deleted while the server ran.
	for id := range r.notifyState {
		if _, ok := next[id]; !ok {
			delete(r.notifyState, id)
		}
	}
}

func (r *Runner) schedule(ctx context.Context, now time.Time) {
	max := r.cfg.MaxConcurrency

	r.mu.Lock()
	var ready []storage.Monitor
	for id, m := range r.monitors {
		if !m.Enabled || r.running[id] || len(r.running) >= max {
			continue
		}
		if t, ok := r.nextDue[id]; ok && t.After(now) {
			continue
		}
		r.running[id] = true
		ready = append(ready, m)
	}
	r.mu.Unlock()

	for _, m := range ready {
		r.wg.Add(1)
		go r.probeAsync(ctx, m)
	}
}

func (r *Runner) probeAsync(parent context.Context, m storage.Monitor) {
	defer r.wg.Done()
	defer r.finish(m.ID)

	timeout := r.targetTimeout(m)
	pctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	l := r.monitorLock(m.ID)
	l.Lock()
	res := r.prober.Probe(pctx, targetFrom(m, r.cfg.DefaultTimeout))
	// Persist under a context independent of parent: a shutdown must not lose the
	// in-flight result, and the probe's own deadline has likely expired anyway.
	rctx, rcancel := context.WithTimeout(context.WithoutCancel(parent), 10*time.Second)
	defer rcancel()
	r.record(rctx, m, res)
	l.Unlock()
}

// finish marks the probe complete and schedules the next run relative to
// completion, so a slow probe does not pile up.
func (r *Runner) finish(id int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.running, id)
	m, ok := r.monitors[id]
	if !ok {
		delete(r.nextDue, id)
		return
	}
	interval := time.Duration(m.IntervalSeconds) * time.Second
	if interval <= 0 {
		interval = r.cfg.DefaultInterval
	}
	r.nextDue[id] = time.Now().Add(interval)
}

// record persists one result and emits the resulting transition. It is the only
// place that publishes monitor SSE events and sends notifications, shared by the
// scheduler and CheckNow.
func (r *Runner) record(ctx context.Context, m storage.Monitor, res Result) storage.MonitorTransition {
	ts := r.now().Unix()
	tr, err := r.store.RecordMonitorResult(ctx, resultFrom(m.ID, ts, res), r.cfg.FailureThreshold)
	if err != nil {
		r.logger.Error("monitor: record result", "monitor_id", m.ID, "err", err)
		return storage.MonitorTransition{}
	}
	if !tr.Recorded {
		return tr
	}
	r.publishEvent(m, ts, res, tr)
	r.notifyTransition(m, res, tr, ts)
	return tr
}

func (r *Runner) publishEvent(m storage.Monitor, ts int64, res Result, tr storage.MonitorTransition) {
	if r.publish == nil {
		return
	}
	ev := Event{
		MonitorID:  m.ID,
		TS:         ts,
		OK:         res.OK,
		FailStreak: tr.FailStreak,
		Down:       tr.Down,
		DownSince:  tr.DownSince,
		Started:    tr.Started,
		Recovered:  tr.Recovered,
	}
	if res.HasLatency {
		v := res.LatencyMS
		ev.LatencyMS = &v
	}
	if res.HasStatus {
		v := res.StatusCode
		ev.StatusCode = &v
	}
	if !res.OK {
		ev.ErrorKind = res.Kind
		ev.Error = res.Err
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		r.logger.Warn("monitor: marshal event", "monitor_id", m.ID, "err", err)
		return
	}
	r.publish(payload)
}

// notifyTransition sends the down/recovery notification and, while the monitor
// stays down, a reminder on an exponential backoff schedule. A restart anchors
// the schedule at the persisted down_since time, so it can send at most one
// catch-up reminder instead of starting a fresh burst.
func (r *Runner) notifyTransition(m storage.Monitor, res Result, tr storage.MonitorTransition, ts int64) {
	if r.notify == nil {
		return
	}
	switch {
	case tr.Started:
		r.setNotifyState(m.ID, monitorNotifyState{lastSent: ts})
		r.send(m, fmt.Sprintf("%s is DOWN", m.Name),
			fmt.Sprintf("%s failed %d probes in a row: %s", targetLabel(m), tr.FailStreak, res.Err),
			alert.PriorityHigh)
	case tr.Recovered:
		r.clearNotifyState(m.ID)
		r.send(m, fmt.Sprintf("%s is UP", m.Name),
			fmt.Sprintf("%s is reachable again.", targetLabel(m)),
			alert.PriorityNormal)
	case tr.Down:
		r.maybeRemind(m, res, tr, ts)
	}
}

// maybeRemind sends a "still down" notification when the backoff delay since
// the previous notification has elapsed. Every result updates the schedule, but
// reminders stop growing at NotifyCooldownMax and reset on recovery.
func (r *Runner) maybeRemind(m storage.Monitor, res Result, tr storage.MonitorTransition, ts int64) {
	backoff := alert.Backoff{Base: r.cfg.NotifyCooldown, Max: r.cfg.NotifyCooldownMax}.Sanitized()
	if backoff.Base <= 0 {
		return
	}

	r.mu.Lock()
	st, ok := r.notifyState[m.ID]
	if !ok {
		// First probe after a restart while still down: pretend the transition
		// notification happened at down_since, so the schedule continues rather
		// than restarting from zero.
		anchor := tr.DownSince
		if anchor <= 0 || anchor > ts {
			anchor = ts
		}
		st = &monitorNotifyState{lastSent: anchor}
		r.notifyState[m.ID] = st
	}
	due := st.lastSent + int64(backoff.Delay(st.reminders)/time.Second)
	if ts < due {
		r.mu.Unlock()
		return
	}
	st.lastSent = ts
	st.reminders++
	r.mu.Unlock()

	detail := targetLabel(m) + " is still unreachable"
	if tr.DownSince > 0 && ts > tr.DownSince {
		detail += " after " + humanDuration(time.Duration(ts-tr.DownSince)*time.Second)
	}
	if res.Err != "" {
		detail += ": " + res.Err
	}
	r.send(m, fmt.Sprintf("%s is STILL DOWN", m.Name), detail, alert.PriorityHigh)
}

func (r *Runner) setNotifyState(id int64, st monitorNotifyState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notifyState[id] = &st
}

func (r *Runner) clearNotifyState(id int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.notifyState, id)
}

func (r *Runner) send(m storage.Monitor, title, message string, priority int) {
	nctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := r.notify.Notify(nctx, title, message, priority); err != nil {
		r.logger.Warn("monitor: notify", "monitor_id", m.ID, "err", err)
	}
}

// humanDuration renders a duration for notification text (for example "2h10m").
func humanDuration(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

func (r *Runner) retain(ctx context.Context, now time.Time) {
	if r.cfg.Retention <= 0 {
		return
	}
	cutoff := now.Add(-r.cfg.Retention).Unix()
	if err := r.store.DeleteMonitorHistoryBefore(ctx, cutoff); err != nil {
		r.logger.Error("monitor: retention", "err", err)
	}
}

func (r *Runner) monitorLock(id int64) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.locks[id]
	if !ok {
		l = &sync.Mutex{}
		r.locks[id] = l
	}
	return l
}

func (r *Runner) targetTimeout(m storage.Monitor) time.Duration {
	t := time.Duration(m.TimeoutSeconds) * time.Second
	if t <= 0 {
		t = r.cfg.DefaultTimeout
	}
	return t
}

func targetFrom(m storage.Monitor, fallbackTimeout time.Duration) Target {
	timeout := time.Duration(m.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = fallbackTimeout
	}
	return Target{
		Kind:           m.Kind,
		Host:           m.Target,
		Port:           m.Port,
		Scheme:         m.Scheme,
		Path:           m.Path,
		ExpectedStatus: m.ExpectedStatus,
		InsecureTLS:    m.InsecureTLS,
		Timeout:        timeout,
	}
}

func resultFrom(id, ts int64, res Result) storage.MonitorResult {
	r := storage.MonitorResult{
		MonitorID: id,
		TS:        ts,
		OK:        res.OK,
		ErrorKind: res.Kind,
		Error:     res.Err,
	}
	if res.OK && res.HasLatency {
		v := res.LatencyMS
		r.LatencyMS = &v
	}
	if res.HasStatus {
		v := res.StatusCode
		r.StatusCode = &v
	}
	return r
}

// targetLabel renders a monitor target for human-readable notifications.
func targetLabel(m storage.Monitor) string {
	switch m.Kind {
	case "http":
		scheme := m.Scheme
		if scheme == "" {
			scheme = "https"
		}
		path := m.Path
		if path == "" {
			path = "/"
		}
		return scheme + "://" + hostForURL(m.Target, m.Port) + path
	case "tcp":
		return "tcp://" + hostForURL(m.Target, m.Port)
	default:
		return m.Target
	}
}
