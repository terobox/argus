package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// Monitor kinds. They mirror the probe types implemented in server/monitor.
const (
	MonitorKindICMP = "icmp"
	MonitorKindHTTP = "http"
	MonitorKindTCP  = "tcp"
)

// Monitor is a configured external probe target plus its most recent state.
// The configuration columns are edited by the admin API; the last_* / fail_streak
// / down columns are written by RecordMonitorResult so the list view can render
// current status without touching the results table.
type Monitor struct {
	ID              int64
	Name            string
	Kind            string
	Target          string
	Port            int
	Scheme          string
	Path            string
	ExpectedStatus  int
	InsecureTLS     bool
	IntervalSeconds int
	TimeoutSeconds  int
	Enabled         bool
	Tags            []string

	LastChecked    int64
	LastOK         bool
	LastLatencyMS  *int64
	LastStatusCode *int
	LastErrorKind  string
	LastError      string
	FailStreak     int
	Down           bool
	DownSince      int64

	CreatedAt int64
	UpdatedAt int64
	// DeletedAt is 0 for a live monitor, or the unix time it was moved to the
	// deleted list. Deleted monitors are never probed and are hidden from every
	// read except ListDeletedMonitors and GetMonitorAny.
	DeletedAt int64
}

// monitorColumns lists the monitors columns in the order scanMonitor expects.
const monitorColumns = `id, name, kind, target, port, scheme, path, expected_status,
	insecure_tls, interval_seconds, timeout_seconds, enabled, tags,
	last_checked, last_ok, last_latency_ms, last_status_code, last_error_kind,
	last_error, fail_streak, down, down_since, created_at, updated_at, deleted_at`

// scanMonitor reads one monitor row in monitorColumns order.
func scanMonitor(sc scanner) (Monitor, error) {
	var (
		m                           Monitor
		insecure, enabled, lastOK   int
		down                        int
		tags                        string
		lastLatency, lastStatusCode sql.NullInt64
	)
	err := sc.Scan(
		&m.ID, &m.Name, &m.Kind, &m.Target, &m.Port, &m.Scheme, &m.Path,
		&m.ExpectedStatus, &insecure, &m.IntervalSeconds, &m.TimeoutSeconds,
		&enabled, &tags, &m.LastChecked, &lastOK, &lastLatency, &lastStatusCode,
		&m.LastErrorKind, &m.LastError, &m.FailStreak, &down, &m.DownSince,
		&m.CreatedAt, &m.UpdatedAt, &m.DeletedAt,
	)
	if err != nil {
		return Monitor{}, err
	}
	m.InsecureTLS = insecure != 0
	m.Enabled = enabled != 0
	m.LastOK = lastOK != 0
	m.Down = down != 0
	m.Tags = parseTags(tags)
	if lastLatency.Valid {
		v := lastLatency.Int64
		m.LastLatencyMS = &v
	}
	if lastStatusCode.Valid {
		v := int(lastStatusCode.Int64)
		m.LastStatusCode = &v
	}
	return m, nil
}

// CreateMonitor inserts a monitor and returns its new ID. State columns start at
// their zero values: a fresh monitor is "pending" until its first probe.
func (s *Store) CreateMonitor(ctx context.Context, m Monitor) (int64, error) {
	tags, err := json.Marshal(m.Tags)
	if err != nil {
		return 0, fmt.Errorf("marshal monitor tags: %w", err)
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO monitors
		(name, kind, target, port, scheme, path, expected_status, insecure_tls,
		 interval_seconds, timeout_seconds, enabled, tags, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.Name, m.Kind, m.Target, m.Port, m.Scheme, m.Path, m.ExpectedStatus,
		boolInt(m.InsecureTLS), m.IntervalSeconds, m.TimeoutSeconds,
		boolInt(m.Enabled), string(tags), m.CreatedAt, m.UpdatedAt)
	if err != nil {
		return 0, fmt.Errorf("create monitor: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("create monitor: %w", err)
	}
	return id, nil
}

// UpdateMonitor replaces a monitor's configuration. It deliberately does not
// touch the state columns (last_*, fail_streak, down): editing a monitor must not
// fabricate or erase its current availability state.
func (s *Store) UpdateMonitor(ctx context.Context, m Monitor) (bool, error) {
	tags, err := json.Marshal(m.Tags)
	if err != nil {
		return false, fmt.Errorf("marshal monitor tags: %w", err)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE monitors SET
			name = ?, kind = ?, target = ?, port = ?, scheme = ?, path = ?,
			expected_status = ?, insecure_tls = ?, interval_seconds = ?,
			timeout_seconds = ?, enabled = ?, tags = ?, updated_at = ?
		WHERE id = ? AND deleted_at = 0`,
		m.Name, m.Kind, m.Target, m.Port, m.Scheme, m.Path, m.ExpectedStatus,
		boolInt(m.InsecureTLS), m.IntervalSeconds, m.TimeoutSeconds,
		boolInt(m.Enabled), string(tags), m.UpdatedAt, m.ID)
	if err != nil {
		return false, fmt.Errorf("update monitor: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("update monitor: %w", err)
	}
	return n > 0, nil
}

// DeleteMonitor soft-deletes a monitor: it stops being probed and disappears
// from the monitor list, but its configuration and history are kept so it can be
// reviewed on the deleted list and restored. Deleting a monitor that is already
// deleted, or does not exist, is a no-op.
func (s *Store) DeleteMonitor(ctx context.Context, id int64) error {
	now := time.Now().Unix()
	if _, err := s.db.ExecContext(ctx,
		`UPDATE monitors SET deleted_at = ?, updated_at = ? WHERE id = ? AND deleted_at = 0`,
		now, now, id); err != nil {
		return fmt.Errorf("delete monitor: %w", err)
	}
	return nil
}

// RestoreMonitor brings a soft-deleted monitor back and reports whether one was
// restored (false when the id is unknown or the monitor is not deleted).
func (s *Store) RestoreMonitor(ctx context.Context, id int64) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE monitors SET deleted_at = 0, updated_at = ? WHERE id = ? AND deleted_at != 0`,
		time.Now().Unix(), id)
	if err != nil {
		return false, fmt.Errorf("restore monitor: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("restore monitor: %w", err)
	}
	return n > 0, nil
}

// GetMonitor returns one live monitor, or ok=false if it does not exist or has
// been deleted.
func (s *Store) GetMonitor(ctx context.Context, id int64) (Monitor, bool, error) {
	return s.getMonitor(ctx, id, false)
}

// GetMonitorAny is GetMonitor including soft-deleted monitors. Restore needs it
// to inspect the monitor it is about to bring back.
func (s *Store) GetMonitorAny(ctx context.Context, id int64) (Monitor, bool, error) {
	return s.getMonitor(ctx, id, true)
}

func (s *Store) getMonitor(ctx context.Context, id int64, includeDeleted bool) (Monitor, bool, error) {
	q := `SELECT ` + monitorColumns + ` FROM monitors WHERE id = ?`
	if !includeDeleted {
		q += ` AND deleted_at = 0`
	}
	m, err := scanMonitor(s.db.QueryRowContext(ctx, q, id))
	if err == sql.ErrNoRows {
		return Monitor{}, false, nil
	}
	if err != nil {
		return Monitor{}, false, fmt.Errorf("get monitor: %w", err)
	}
	return m, true, nil
}

// ListMonitors returns every live monitor ordered by name then id, so the
// dashboard order is stable across reloads. Deleted monitors are excluded, which
// also keeps them out of the probe schedule.
func (s *Store) ListMonitors(ctx context.Context) ([]Monitor, error) {
	return s.listMonitors(ctx, `WHERE deleted_at = 0 ORDER BY name COLLATE NOCASE, id`)
}

// ListDeletedMonitors returns the soft-deleted monitors, most recently deleted
// first.
func (s *Store) ListDeletedMonitors(ctx context.Context) ([]Monitor, error) {
	return s.listMonitors(ctx, `WHERE deleted_at != 0 ORDER BY deleted_at DESC, id DESC`)
}

func (s *Store) listMonitors(ctx context.Context, tail string) ([]Monitor, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+monitorColumns+` FROM monitors `+tail)
	if err != nil {
		return nil, fmt.Errorf("list monitors: %w", err)
	}
	defer rows.Close()

	out := make([]Monitor, 0, 8)
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			return nil, fmt.Errorf("list monitors scan: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MonitorResult is one probe outcome. LatencyMS and StatusCode are nil when not
// applicable (failed probes carry no latency; only HTTP probes carry a status).
type MonitorResult struct {
	MonitorID  int64
	TS         int64
	OK         bool
	LatencyMS  *int64
	StatusCode *int
	ErrorKind  string
	Error      string
}

// MonitorTransition reports the state change caused by a recorded result. It is
// computed inside RecordMonitorResult's transaction, so concurrent probes (a
// scheduled one and a manual "check now") cannot both observe or emit the same
// down/recovery transition.
type MonitorTransition struct {
	Recorded   bool // false when the monitor was deleted mid-probe
	FailStreak int
	Down       bool
	DownSince  int64
	Started    bool // transitioned to down
	Recovered  bool // transitioned back to up
}

// RecordMonitorResult atomically appends a result, updates the monitor's cached
// state, and opens/closes an incident when the thresholded state changes. A
// monitor is considered down once it has failed `threshold` probes in a row;
// deriving "down" from the streak rather than each single probe keeps one
// transient failure from flapping the dashboard.
func (s *Store) RecordMonitorResult(ctx context.Context, r MonitorResult, threshold int) (MonitorTransition, error) {
	if threshold < 1 {
		threshold = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return MonitorTransition{}, fmt.Errorf("record monitor result: %w", err)
	}
	defer tx.Rollback()

	var (
		failStreak int
		down       int
		downSince  int64
	)
	err = tx.QueryRowContext(ctx,
		`SELECT fail_streak, down, down_since FROM monitors WHERE id = ? AND deleted_at = 0`, r.MonitorID).
		Scan(&failStreak, &down, &downSince)
	if err == sql.ErrNoRows {
		return MonitorTransition{}, nil
	}
	if err != nil {
		return MonitorTransition{}, fmt.Errorf("record monitor result: load state: %w", err)
	}

	prevDown := down != 0
	newStreak := 0
	if !r.OK {
		newStreak = failStreak + 1
	}
	newDown := newStreak >= threshold
	started := newDown && !prevDown
	recovered := !newDown && prevDown
	if started {
		downSince = r.TS
	}
	if recovered {
		downSince = 0
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE monitors SET
			last_checked = ?, last_ok = ?, last_latency_ms = ?, last_status_code = ?,
			last_error_kind = ?, last_error = ?, fail_streak = ?, down = ?, down_since = ?
		WHERE id = ?`,
		r.TS, boolInt(r.OK), nullableInt64(r.LatencyMS), nullableInt32(r.StatusCode),
		r.ErrorKind, r.Error, newStreak, boolInt(newDown), downSince, r.MonitorID); err != nil {
		return MonitorTransition{}, fmt.Errorf("record monitor result: update state: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT OR REPLACE INTO monitor_results
		(monitor_id, ts, ok, latency_ms, status_code, error_kind, error)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.MonitorID, r.TS, boolInt(r.OK), nullableInt64(r.LatencyMS),
		nullableInt32(r.StatusCode), r.ErrorKind, r.Error); err != nil {
		return MonitorTransition{}, fmt.Errorf("record monitor result: insert: %w", err)
	}

	if started {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO monitor_incidents (monitor_id, started_at, error_kind, error)
			VALUES (?, ?, ?, ?)`,
			r.MonitorID, r.TS, r.ErrorKind, r.Error); err != nil {
			return MonitorTransition{}, fmt.Errorf("record monitor result: open incident: %w", err)
		}
	}
	if recovered {
		if _, err := tx.ExecContext(ctx, `
			UPDATE monitor_incidents SET ended_at = ?
			WHERE monitor_id = ? AND ended_at IS NULL`, r.TS, r.MonitorID); err != nil {
			return MonitorTransition{}, fmt.Errorf("record monitor result: close incident: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return MonitorTransition{}, fmt.Errorf("record monitor result: commit: %w", err)
	}
	return MonitorTransition{
		Recorded:   true,
		FailStreak: newStreak,
		Down:       newDown,
		DownSince:  downSince,
		Started:    started,
		Recovered:  recovered,
	}, nil
}

// QueryMonitorResults returns the newest `limit` results for a monitor within
// [from, to]. It backs the "recent checks" table, which is why the order is
// descending.
func (s *Store) QueryMonitorResults(ctx context.Context, id, from, to int64, limit int) ([]MonitorResult, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT monitor_id, ts, ok, latency_ms, status_code, error_kind, error
		FROM monitor_results
		WHERE monitor_id = ? AND ts BETWEEN ? AND ?
		ORDER BY ts DESC LIMIT ?`, id, from, to, limit)
	if err != nil {
		return nil, fmt.Errorf("query monitor results: %w", err)
	}
	defer rows.Close()

	out := make([]MonitorResult, 0, limit)
	for rows.Next() {
		var (
			r                   MonitorResult
			ok                  int
			latency, statusCode sql.NullInt64
		)
		if err := rows.Scan(&r.MonitorID, &r.TS, &ok, &latency, &statusCode,
			&r.ErrorKind, &r.Error); err != nil {
			return nil, fmt.Errorf("query monitor results scan: %w", err)
		}
		r.OK = ok != 0
		if latency.Valid {
			v := latency.Int64
			r.LatencyMS = &v
		}
		if statusCode.Valid {
			v := int(statusCode.Int64)
			r.StatusCode = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MonitorPoint is one aggregated bucket of probe results. Avg/MaxLatencyMS are
// nil when the bucket has no successful probe (failures carry no latency).
type MonitorPoint struct {
	TS           int64    `json:"ts"`
	Count        int      `json:"count"`
	OKCount      int      `json:"ok_count"`
	OKRatio      float64  `json:"ok_ratio"`
	AvgLatencyMS *float64 `json:"avg_latency_ms,omitempty"`
	MaxLatencyMS *int64   `json:"max_latency_ms,omitempty"`
}

// QueryMonitorPoints returns the probe history for a monitor aggregated into
// buckets of `bucket` seconds (bucket <= 1 returns the raw rows). Aggregating in
// SQL keeps a 30-day chart to a few hundred points instead of tens of thousands.
func (s *Store) QueryMonitorPoints(ctx context.Context, id, from, to, bucket int64) ([]MonitorPoint, error) {
	if bucket <= 1 {
		rows, err := s.db.QueryContext(ctx, `
			SELECT ts, ok, latency_ms FROM monitor_results
			WHERE monitor_id = ? AND ts BETWEEN ? AND ? ORDER BY ts`, id, from, to)
		if err != nil {
			return nil, fmt.Errorf("query monitor points: %w", err)
		}
		defer rows.Close()

		var out []MonitorPoint
		for rows.Next() {
			var (
				p       MonitorPoint
				ok      int
				latency sql.NullInt64
			)
			if err := rows.Scan(&p.TS, &ok, &latency); err != nil {
				return nil, fmt.Errorf("query monitor points scan: %w", err)
			}
			p.Count = 1
			if ok != 0 {
				p.OKCount = 1
				p.OKRatio = 1
				if latency.Valid {
					v := float64(latency.Int64)
					m := latency.Int64
					p.AvgLatencyMS = &v
					p.MaxLatencyMS = &m
				}
			}
			out = append(out, p)
		}
		return out, rows.Err()
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT (ts / ?) * ? AS bucket_ts,
		       COUNT(*), COALESCE(SUM(ok), 0),
		       AVG(CASE WHEN ok = 1 THEN latency_ms END),
		       MAX(CASE WHEN ok = 1 THEN latency_ms END)
		FROM monitor_results
		WHERE monitor_id = ? AND ts BETWEEN ? AND ?
		GROUP BY bucket_ts ORDER BY bucket_ts`,
		bucket, bucket, id, from, to)
	if err != nil {
		return nil, fmt.Errorf("query monitor points: %w", err)
	}
	defer rows.Close()

	var out []MonitorPoint
	for rows.Next() {
		var (
			p   MonitorPoint
			avg sql.NullFloat64
			max sql.NullInt64
		)
		if err := rows.Scan(&p.TS, &p.Count, &p.OKCount, &avg, &max); err != nil {
			return nil, fmt.Errorf("query monitor points scan: %w", err)
		}
		if p.Count > 0 {
			p.OKRatio = float64(p.OKCount) / float64(p.Count)
		}
		if avg.Valid {
			v := avg.Float64
			p.AvgLatencyMS = &v
		}
		if max.Valid {
			v := max.Int64
			p.MaxLatencyMS = &v
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// MonitorSummaryData is an availability/latency roll-up over a window.
type MonitorSummaryData struct {
	From          int64
	To            int64
	Total         int64
	OK            int64
	HasData       bool
	UptimePercent float64
	AvgLatencyMS  *float64
	P95LatencyMS  *float64
}

// MonitorSummary aggregates counts, average latency, and p95 latency for a
// window. p95 is computed by offset into the latency-ordered successful probes,
// which avoids pulling every row into memory.
func (s *Store) MonitorSummary(ctx context.Context, id, from, to int64) (MonitorSummaryData, error) {
	out := MonitorSummaryData{From: from, To: to}
	var (
		total int64
		ok    int64
		avg   sql.NullFloat64
	)
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(ok), 0),
		       AVG(CASE WHEN ok = 1 THEN latency_ms END)
		FROM monitor_results
		WHERE monitor_id = ? AND ts BETWEEN ? AND ?`, id, from, to).
		Scan(&total, &ok, &avg); err != nil {
		return out, fmt.Errorf("monitor summary: %w", err)
	}
	out.Total = total
	out.OK = ok
	out.HasData = total > 0
	if total > 0 {
		out.UptimePercent = float64(ok) / float64(total) * 100
	}
	if avg.Valid {
		v := avg.Float64
		out.AvgLatencyMS = &v
	}
	if ok > 0 {
		offset := int(float64(ok) * 0.95)
		if offset >= int(ok) {
			offset = int(ok) - 1
		}
		var p95 sql.NullInt64
		if err := s.db.QueryRowContext(ctx, `
			SELECT latency_ms FROM monitor_results
			WHERE monitor_id = ? AND ts BETWEEN ? AND ? AND ok = 1 AND latency_ms IS NOT NULL
			ORDER BY latency_ms LIMIT 1 OFFSET ?`, id, from, to, offset).
			Scan(&p95); err != nil && err != sql.ErrNoRows {
			return out, fmt.Errorf("monitor summary p95: %w", err)
		}
		if p95.Valid {
			v := float64(p95.Int64)
			out.P95LatencyMS = &v
		}
	}
	return out, nil
}

// MonitorIncident is one down interval. EndedAt is nil while the monitor is
// still down.
type MonitorIncident struct {
	StartedAt int64
	EndedAt   *int64
	ErrorKind string
	Error     string
}

// QueryMonitorIncidents returns incidents overlapping [from, to], newest first.
// An incident that started before the window but is still open (or ended inside
// it) is included, so the list does not hide an outage that began earlier.
func (s *Store) QueryMonitorIncidents(ctx context.Context, id, from, to int64, limit int) ([]MonitorIncident, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT started_at, ended_at, error_kind, error FROM monitor_incidents
		WHERE monitor_id = ? AND (ended_at IS NULL OR ended_at >= ?) AND started_at <= ?
		ORDER BY started_at DESC LIMIT ?`, id, from, to, limit)
	if err != nil {
		return nil, fmt.Errorf("query monitor incidents: %w", err)
	}
	defer rows.Close()

	out := make([]MonitorIncident, 0, limit)
	for rows.Next() {
		var (
			inc   MonitorIncident
			ended sql.NullInt64
		)
		if err := rows.Scan(&inc.StartedAt, &ended, &inc.ErrorKind, &inc.Error); err != nil {
			return nil, fmt.Errorf("query monitor incidents scan: %w", err)
		}
		if ended.Valid {
			v := ended.Int64
			inc.EndedAt = &v
		}
		out = append(out, inc)
	}
	return out, rows.Err()
}

// DeleteMonitorHistoryBefore removes results and closed incidents older than
// cutoff. Open incidents are left in place: they still describe the current
// outage and will be closed (and then aged out) on recovery.
func (s *Store) DeleteMonitorHistoryBefore(ctx context.Context, cutoff int64) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM monitor_results WHERE ts < ?`, cutoff); err != nil {
		return fmt.Errorf("delete monitor results: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM monitor_incidents WHERE ended_at IS NOT NULL AND ended_at < ?`, cutoff); err != nil {
		return fmt.Errorf("delete monitor incidents: %w", err)
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableInt32(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
