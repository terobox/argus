package storage

import (
	"context"
	"testing"
)

func testMonitor(name string) Monitor {
	return Monitor{
		Name:            name,
		Kind:            MonitorKindHTTP,
		Target:          "example.com",
		Scheme:          "https",
		Path:            "/",
		ExpectedStatus:  200,
		IntervalSeconds: 60,
		TimeoutSeconds:  5,
		Enabled:         true,
		Tags:            []string{"edge"},
		CreatedAt:       100,
		UpdatedAt:       100,
	}
}

func TestMonitorCRUD(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	id, err := s.CreateMonitor(ctx, testMonitor("Hetzner audc08"))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if id <= 0 {
		t.Fatalf("id = %d, want > 0", id)
	}

	m, ok, err := s.GetMonitor(ctx, id)
	if err != nil || !ok {
		t.Fatalf("get: ok=%v err=%v", ok, err)
	}
	if m.Name != "Hetzner audc08" || m.Target != "example.com" || !m.Enabled {
		t.Fatalf("unexpected monitor: %+v", m)
	}
	if len(m.Tags) != 1 || m.Tags[0] != "edge" {
		t.Fatalf("tags = %v, want [edge]", m.Tags)
	}
	if m.LastChecked != 0 || m.LastOK || m.Down || m.FailStreak != 0 {
		t.Fatalf("fresh monitor should be pending, got %+v", m)
	}

	// Update only the configuration; state columns must be preserved.
	if _, err := s.RecordMonitorResult(ctx, MonitorResult{MonitorID: id, TS: 500, OK: true, LatencyMS: int64Ptr(12)}, 1); err != nil {
		t.Fatalf("record: %v", err)
	}
	upd := m
	upd.Name = "renamed"
	upd.Target = "other.example"
	upd.Enabled = false
	upd.UpdatedAt = 200
	changed, err := s.UpdateMonitor(ctx, upd)
	if err != nil || !changed {
		t.Fatalf("update: changed=%v err=%v", changed, err)
	}
	got, _, err := s.GetMonitor(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "renamed" || got.Target != "other.example" || got.Enabled {
		t.Fatalf("update not applied: %+v", got)
	}
	if got.LastChecked != 500 || !got.LastOK || got.LastLatencyMS == nil || *got.LastLatencyMS != 12 {
		t.Fatalf("update erased state: %+v", got)
	}

	if err := s.DeleteMonitor(ctx, id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, ok, err := s.GetMonitor(ctx, id); err != nil || ok {
		t.Fatalf("deleted monitor still visible: ok=%v err=%v", ok, err)
	}
	// A soft delete keeps the history so the monitor can be reviewed or restored.
	if rows, err := s.QueryMonitorResults(ctx, id, 0, 1000, 10); err != nil || len(rows) == 0 {
		t.Fatalf("results should survive a soft delete: n=%d err=%v", len(rows), err)
	}
}

func TestListMonitorsOrdered(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for _, name := range []string{"zeta", "Alpha", "mid"} {
		if _, err := s.CreateMonitor(ctx, testMonitor(name)); err != nil {
			t.Fatal(err)
		}
	}
	ms, err := s.ListMonitors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 3 {
		t.Fatalf("got %d, want 3", len(ms))
	}
	want := []string{"Alpha", "mid", "zeta"}
	for i, m := range ms {
		if m.Name != want[i] {
			t.Errorf("monitor[%d] = %q, want %q", i, m.Name, want[i])
		}
	}
}

func TestRecordMonitorResultTransitions(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	id, err := s.CreateMonitor(ctx, testMonitor("down-test"))
	if err != nil {
		t.Fatal(err)
	}

	fail := func(ts int64) MonitorTransition {
		t.Helper()
		tr, err := s.RecordMonitorResult(ctx, MonitorResult{
			MonitorID: id, TS: ts, OK: false,
			ErrorKind: "timeout", Error: "timed out",
		}, 3)
		if err != nil {
			t.Fatalf("record fail: %v", err)
		}
		return tr
	}

	if tr := fail(100); tr.FailStreak != 1 || tr.Down || tr.Started {
		t.Fatalf("first failure: %+v", tr)
	}
	if tr := fail(110); tr.FailStreak != 2 || tr.Down || tr.Started {
		t.Fatalf("second failure: %+v", tr)
	}
	if tr := fail(120); tr.FailStreak != 3 || !tr.Down || !tr.Started || tr.DownSince != 120 {
		t.Fatalf("threshold failure: %+v", tr)
	}
	if tr := fail(130); tr.FailStreak != 4 || !tr.Down || tr.Started {
		t.Fatalf("continued failure: %+v", tr)
	}

	tr, err := s.RecordMonitorResult(ctx, MonitorResult{
		MonitorID: id, TS: 140, OK: true, LatencyMS: int64Ptr(7),
	}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if tr.FailStreak != 0 || tr.Down || !tr.Recovered || tr.DownSince != 0 {
		t.Fatalf("recovery: %+v", tr)
	}
	// A second success is not another recovery.
	tr, err = s.RecordMonitorResult(ctx, MonitorResult{MonitorID: id, TS: 150, OK: true, LatencyMS: int64Ptr(8)}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Recovered || tr.Started {
		t.Fatalf("duplicate transition: %+v", tr)
	}

	m, _, err := s.GetMonitor(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.FailStreak != 0 || m.Down || m.LastErrorKind != "" || m.LastError != "" {
		t.Fatalf("state after recovery: %+v", m)
	}
	if m.LastLatencyMS == nil || *m.LastLatencyMS != 8 || !m.LastOK {
		t.Fatalf("last result not stored: %+v", m)
	}

	incs, err := s.QueryMonitorIncidents(ctx, id, 0, 1000, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(incs) != 1 {
		t.Fatalf("got %d incidents, want 1", len(incs))
	}
	if incs[0].StartedAt != 120 || incs[0].EndedAt == nil || *incs[0].EndedAt != 140 {
		t.Fatalf("incident = %+v", incs[0])
	}
}

func TestRecordMonitorResultMissingMonitor(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	tr, err := s.RecordMonitorResult(ctx, MonitorResult{MonitorID: 999, TS: 1, OK: true}, 1)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if tr.Recorded {
		t.Fatalf("deleted monitor should not record: %+v", tr)
	}
}

func TestQueryMonitorPointsAndSummary(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	id, err := s.CreateMonitor(ctx, testMonitor("points"))
	if err != nil {
		t.Fatal(err)
	}
	rows := []MonitorResult{
		{MonitorID: id, TS: 100, OK: true, LatencyMS: int64Ptr(10)},
		{MonitorID: id, TS: 101, OK: false, ErrorKind: "timeout", Error: "timed out"},
		{MonitorID: id, TS: 119, OK: true, LatencyMS: int64Ptr(30)},
		{MonitorID: id, TS: 130, OK: true, LatencyMS: int64Ptr(20)},
	}
	for _, r := range rows {
		if _, err := s.RecordMonitorResult(ctx, r, 100); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := s.QueryMonitorPoints(ctx, id, 0, 200, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 4 {
		t.Fatalf("raw points = %d, want 4", len(raw))
	}
	if raw[0].TS != 100 || raw[0].OKCount != 1 || raw[0].OKRatio != 1 ||
		raw[0].AvgLatencyMS == nil || *raw[0].AvgLatencyMS != 10 {
		t.Fatalf("raw[0] = %+v", raw[0])
	}
	if raw[1].OKCount != 0 || raw[1].AvgLatencyMS != nil {
		t.Fatalf("failed raw point = %+v", raw[1])
	}

	bucketed, err := s.QueryMonitorPoints(ctx, id, 0, 200, 60)
	if err != nil {
		t.Fatal(err)
	}
	if len(bucketed) != 2 {
		t.Fatalf("buckets = %d, want 2", len(bucketed))
	}
	if bucketed[0].TS != 60 || bucketed[0].Count != 3 || bucketed[0].OKCount != 2 {
		t.Fatalf("bucket[0] = %+v", bucketed[0])
	}
	if got := bucketed[0].OKRatio; got < 0.66 || got > 0.67 {
		t.Fatalf("ok ratio = %v", got)
	}
	if bucketed[0].AvgLatencyMS == nil || *bucketed[0].AvgLatencyMS != 20 {
		t.Fatalf("avg latency = %v, want 20", bucketed[0].AvgLatencyMS)
	}
	if bucketed[0].MaxLatencyMS == nil || *bucketed[0].MaxLatencyMS != 30 {
		t.Fatalf("max latency = %v, want 30", bucketed[0].MaxLatencyMS)
	}

	sum, err := s.MonitorSummary(ctx, id, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	if !sum.HasData || sum.Total != 4 || sum.OK != 3 {
		t.Fatalf("summary = %+v", sum)
	}
	if got := sum.UptimePercent; got < 74.9 || got > 75.1 {
		t.Fatalf("uptime = %v, want 75", got)
	}
	if sum.AvgLatencyMS == nil || *sum.AvgLatencyMS != 20 {
		t.Fatalf("avg = %v, want 20", sum.AvgLatencyMS)
	}
	if sum.P95LatencyMS == nil || *sum.P95LatencyMS != 30 {
		t.Fatalf("p95 = %v, want 30", sum.P95LatencyMS)
	}

	empty, err := s.MonitorSummary(ctx, id, 1000, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if empty.HasData || empty.Total != 0 || empty.UptimePercent != 0 || empty.AvgLatencyMS != nil {
		t.Fatalf("empty summary = %+v", empty)
	}
}

func TestDeleteMonitorHistoryBefore(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	id, err := s.CreateMonitor(ctx, testMonitor("retention"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ts := range []int64{100, 1000} {
		if _, err := s.RecordMonitorResult(ctx, MonitorResult{
			MonitorID: id, TS: ts, OK: true, LatencyMS: int64Ptr(5),
		}, 1); err != nil {
			t.Fatal(err)
		}
	}
	// Closed incident (old) and an open incident that started before the cutoff.
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO monitor_incidents (monitor_id, started_at, ended_at) VALUES (?, ?, ?)`,
		id, 50, 60); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO monitor_incidents (monitor_id, started_at, ended_at) VALUES (?, ?, NULL)`,
		id, 70); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteMonitorHistoryBefore(ctx, 500); err != nil {
		t.Fatal(err)
	}

	rows, err := s.QueryMonitorResults(ctx, id, 0, 2000, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].TS != 1000 {
		t.Fatalf("results after retention = %+v", rows)
	}
	incs, err := s.QueryMonitorIncidents(ctx, id, 0, 2000, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(incs) != 1 || incs[0].StartedAt != 70 || incs[0].EndedAt != nil {
		t.Fatalf("incidents after retention = %+v", incs)
	}
}

func int64Ptr(v int64) *int64 { return &v }

func TestMonitorSoftDeleteAndRestore(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	keep, err := s.CreateMonitor(ctx, testMonitor("keep"))
	if err != nil {
		t.Fatal(err)
	}
	gone, err := s.CreateMonitor(ctx, testMonitor("gone"))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteMonitor(ctx, gone); err != nil {
		t.Fatal(err)
	}

	live, _ := s.ListMonitors(ctx)
	if len(live) != 1 || live[0].ID != keep {
		t.Fatalf("live list = %+v, want only %d", live, keep)
	}
	deleted, err := s.ListDeletedMonitors(ctx)
	if err != nil || len(deleted) != 1 || deleted[0].ID != gone || deleted[0].DeletedAt == 0 {
		t.Fatalf("deleted list = %+v, err %v", deleted, err)
	}
	if _, ok, _ := s.GetMonitor(ctx, gone); ok {
		t.Fatal("GetMonitor returned a deleted monitor")
	}
	if m, ok, _ := s.GetMonitorAny(ctx, gone); !ok || m.DeletedAt == 0 {
		t.Fatalf("GetMonitorAny = %+v ok=%v, want the deleted monitor", m, ok)
	}

	// A deleted monitor cannot be edited and does not accumulate results.
	upd := testMonitor("renamed")
	upd.ID = gone
	if changed, err := s.UpdateMonitor(ctx, upd); err != nil || changed {
		t.Fatalf("update of deleted monitor: changed=%v err=%v, want not changed", changed, err)
	}
	tr, err := s.RecordMonitorResult(ctx, MonitorResult{MonitorID: gone, TS: 100, OK: false, ErrorKind: "timeout"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Recorded {
		t.Fatal("a result was recorded for a deleted monitor")
	}

	// Deleting twice keeps the original deletion time.
	first := deleted[0].DeletedAt
	if err := s.DeleteMonitor(ctx, gone); err != nil {
		t.Fatal(err)
	}
	again, _ := s.ListDeletedMonitors(ctx)
	if again[0].DeletedAt != first {
		t.Fatalf("second delete moved deleted_at from %d to %d", first, again[0].DeletedAt)
	}

	// Restore brings it back; restoring a live monitor is a no-op.
	if ok, err := s.RestoreMonitor(ctx, gone); err != nil || !ok {
		t.Fatalf("restore = %v, %v", ok, err)
	}
	if ok, _ := s.RestoreMonitor(ctx, gone); ok {
		t.Fatal("restoring a live monitor reported success")
	}
	if ok, _ := s.RestoreMonitor(ctx, 9999); ok {
		t.Fatal("restoring an unknown id reported success")
	}
	live, _ = s.ListMonitors(ctx)
	if len(live) != 2 {
		t.Fatalf("after restore live = %d, want 2", len(live))
	}
	if d, _ := s.ListDeletedMonitors(ctx); len(d) != 0 {
		t.Fatalf("deleted list not empty after restore: %+v", d)
	}
}
