package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/terobox/argus/pkg/protocol"
	"github.com/terobox/argus/server/monitor"
	"github.com/terobox/argus/server/storage"
)

type stubProber struct {
	res monitor.Result
}

func (p stubProber) Probe(context.Context, monitor.Target) monitor.Result { return p.res }

func validMonitorBody() map[string]any {
	return map[string]any{
		"name":             "Hetzner audc08",
		"kind":             "icmp",
		"target":           "136.243.90.126",
		"interval_seconds": 60,
		"timeout_seconds":  5,
		"tags":             []string{"hetzner", "edge"},
	}
}

func decodeMonitor(t *testing.T, body []byte) monitorView {
	t.Helper()
	var m monitorView
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("decode monitor: %v (body %s)", err, body)
	}
	return m
}

func TestMonitorCRUD(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	cookie, csrf := login(t, srv.Handler(), "admin", "secret")
	h := srv.Handler()

	rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, validMonitorBody())
	if rr.Code != http.StatusCreated {
		t.Fatalf("create = %d, body=%s", rr.Code, rr.Body.String())
	}
	created := decodeMonitor(t, rr.Body.Bytes())
	if created.ID == 0 || created.Name != "Hetzner audc08" || created.Kind != "icmp" {
		t.Fatalf("created = %+v", created)
	}
	if created.Enabled != true || created.ExpectedStatus != 200 || created.Path != "/" || created.Scheme != "https" {
		t.Fatalf("defaults = %+v", created)
	}
	if len(created.Tags) != 2 {
		t.Fatalf("tags = %v", created.Tags)
	}

	detailPath := fmt.Sprintf("/api/v1/monitors/%d", created.ID)
	rr = doJSON(t, h, http.MethodGet, protocol.MonitorsPath, cookie, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list = %d, body=%s", rr.Code, rr.Body.String())
	}
	var list []monitorView
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list = %+v", list)
	}

	// PATCH replaces the configuration.
	body := validMonitorBody()
	body["name"] = "renamed"
	body["enabled"] = false
	rr = doJSON(t, h, http.MethodPatch, detailPath, cookie, csrf, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("patch = %d, body=%s", rr.Code, rr.Body.String())
	}
	patched := decodeMonitor(t, rr.Body.Bytes())
	if patched.Name != "renamed" || patched.Enabled {
		t.Fatalf("patched = %+v", patched)
	}
	if patched.CreatedAt != created.CreatedAt {
		t.Fatalf("created_at changed: %d -> %d", created.CreatedAt, patched.CreatedAt)
	}

	rr = doJSON(t, h, http.MethodGet, detailPath, cookie, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("detail = %d", rr.Code)
	}

	rr = doJSON(t, h, http.MethodDelete, detailPath, cookie, csrf, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete = %d, body=%s", rr.Code, rr.Body.String())
	}
	rr = doJSON(t, h, http.MethodGet, detailPath, cookie, "", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("get deleted = %d, want 404", rr.Code)
	}
}

func TestMonitorValidation(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	cookie, csrf := login(t, srv.Handler(), "admin", "secret")
	h := srv.Handler()

	tests := []struct {
		name  string
		patch func(map[string]any)
	}{
		{"missing name", func(b map[string]any) { delete(b, "name") }},
		{"long name", func(b map[string]any) { b["name"] = strings.Repeat("x", 129) }},
		{"bad kind", func(b map[string]any) { b["kind"] = "udp" }},
		{"missing target", func(b map[string]any) { delete(b, "target") }},
		{"target with scheme", func(b map[string]any) { b["target"] = "https://example.com" }},
		{"target with path", func(b map[string]any) { b["target"] = "example.com/x" }},
		{"tcp without port", func(b map[string]any) { b["kind"] = "tcp" }},
		{"port out of range", func(b map[string]any) { b["port"] = 70000 }},
		{"bad scheme", func(b map[string]any) { b["scheme"] = "ftp" }},
		{"path without slash", func(b map[string]any) { b["path"] = "health" }},
		{"bad expected status", func(b map[string]any) { b["expected_status"] = 42 }},
		{"interval too small", func(b map[string]any) { b["interval_seconds"] = 5 }},
		{"interval too large", func(b map[string]any) { b["interval_seconds"] = 90000 }},
		{"timeout too large", func(b map[string]any) { b["timeout_seconds"] = 61 }},
		{"timeout not below interval", func(b map[string]any) {
			b["interval_seconds"] = 10
			b["timeout_seconds"] = 10
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := validMonitorBody()
			tt.patch(body)
			rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, body)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", rr.Code, rr.Body.String())
			}
		})
	}

	if rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, "not-an-object"); rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON = %d, want 400", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodGet, "/api/v1/monitors/abc", cookie, "", nil); rr.Code != http.StatusBadRequest {
		t.Fatalf("bad id = %d, want 400", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodGet, "/api/v1/monitors/999999", cookie, "", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("missing id = %d, want 404", rr.Code)
	}
}

func TestMonitorAuthAndCSRF(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()

	if rr := doJSON(t, h, http.MethodGet, protocol.MonitorsPath, "", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated list = %d, want 401", rr.Code)
	}

	cookie, _ := login(t, h, "admin", "secret")
	if rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, "", validMonitorBody()); rr.Code != http.StatusForbidden {
		t.Fatalf("create without csrf = %d, want 403", rr.Code)
	}
}

// newMonitorTestServer attaches a runner backed by a deterministic prober.
func newMonitorTestServer(t *testing.T, res monitor.Result) (*Server, *storage.Store) {
	t.Helper()
	srv, store := newTestServer(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runner := monitor.NewRunner(store, logger, stubProber{res: res}, monitor.Config{
		DefaultInterval: time.Minute, DefaultTimeout: 5 * time.Second,
		FailureThreshold: 3, MaxConcurrency: 2,
	}, nil, srv.PublishMonitor)
	srv.SetMonitors(runner)
	return srv, store
}

func TestMonitorCheckNowAndHistory(t *testing.T) {
	srv, store := newMonitorTestServer(t, monitor.Result{
		OK: true, LatencyMS: 23, HasLatency: true, StatusCode: 200, HasStatus: true,
	})
	seedAdmin(t, store, "admin", "secret")
	cookie, csrf := login(t, srv.Handler(), "admin", "secret")
	h := srv.Handler()

	rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, validMonitorBody())
	if rr.Code != http.StatusCreated {
		t.Fatalf("create = %d, body=%s", rr.Code, rr.Body.String())
	}
	m := decodeMonitor(t, rr.Body.Bytes())
	base := fmt.Sprintf("/api/v1/monitors/%d", m.ID)

	rr = doJSON(t, h, http.MethodPost, base+"/check", cookie, csrf, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("check = %d, body=%s", rr.Code, rr.Body.String())
	}
	var chk monitorCheckResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &chk); err != nil {
		t.Fatal(err)
	}
	if !chk.OK || chk.LatencyMS == nil || *chk.LatencyMS != 23 || chk.StatusCode == nil || *chk.StatusCode != 200 {
		t.Fatalf("check response = %+v", chk)
	}
	if !chk.Monitor.LastOK || chk.Monitor.LastChecked == 0 {
		t.Fatalf("monitor state not refreshed: %+v", chk.Monitor)
	}

	rr = doJSON(t, h, http.MethodGet, base+"/checks", cookie, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("checks = %d, body=%s", rr.Code, rr.Body.String())
	}
	var rows []monitorResultView
	if err := json.Unmarshal(rr.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !rows[0].OK {
		t.Fatalf("checks = %+v", rows)
	}

	rr = doJSON(t, h, http.MethodGet, base+"/results", cookie, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("results = %d, body=%s", rr.Code, rr.Body.String())
	}
	var results monitorResultsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &results); err != nil {
		t.Fatal(err)
	}
	if len(results.Points) != 1 || results.Points[0].TS == 0 || results.BucketSeconds != 0 {
		t.Fatalf("results = %+v", results)
	}

	rr = doJSON(t, h, http.MethodGet, base+"/summary", cookie, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("summary = %d, body=%s", rr.Code, rr.Body.String())
	}
	var sum monitorSummaryResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if !sum.HasData || sum.Total != 1 || sum.OK != 1 || sum.UptimePercent != 100 {
		t.Fatalf("summary = %+v", sum)
	}
	if len(sum.Incidents) != 0 {
		t.Fatalf("incidents = %+v", sum.Incidents)
	}
}

func TestMonitorCheckWithoutRunner(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	cookie, csrf := login(t, srv.Handler(), "admin", "secret")
	h := srv.Handler()

	rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, validMonitorBody())
	if rr.Code != http.StatusCreated {
		t.Fatalf("create = %d", rr.Code)
	}
	m := decodeMonitor(t, rr.Body.Bytes())
	rr = doJSON(t, h, http.MethodPost, fmt.Sprintf("/api/v1/monitors/%d/check", m.ID), cookie, csrf, nil)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("check = %d, want 503", rr.Code)
	}
}
