package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/terobox/argus/server/monitor"
	"github.com/terobox/argus/server/netguard"
	"github.com/terobox/argus/server/storage"
)

// Defaults used when a monitor is created without the runner (tests) or when
// the caller omits optional fields.
const (
	defaultMonitorInterval = 60 // seconds
	defaultMonitorTimeout  = 5  // seconds
)

// monitorView is the JSON shape for a monitor, including its cached latest
// state. It intentionally mirrors storage.Monitor with snake_case names.
type monitorView struct {
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	Target          string   `json:"target"`
	Port            int      `json:"port"`
	Scheme          string   `json:"scheme"`
	Path            string   `json:"path"`
	ExpectedStatus  int      `json:"expected_status"`
	InsecureTLS     bool     `json:"insecure_tls"`
	IntervalSeconds int      `json:"interval_seconds"`
	TimeoutSeconds  int      `json:"timeout_seconds"`
	Enabled         bool     `json:"enabled"`
	Tags            []string `json:"tags"`

	LastChecked    int64  `json:"last_checked"`
	LastOK         bool   `json:"last_ok"`
	LastLatencyMS  *int64 `json:"last_latency_ms,omitempty"`
	LastStatusCode *int   `json:"last_status_code,omitempty"`
	LastErrorKind  string `json:"last_error_kind,omitempty"`
	LastError      string `json:"last_error,omitempty"`
	FailStreak     int    `json:"fail_streak"`
	Down           bool   `json:"down"`
	DownSince      int64  `json:"down_since,omitempty"`

	CreatedAt int64 `json:"created_at"`
	UpdatedAt int64 `json:"updated_at"`
	// DeletedAt is set only for monitors on the deleted list.
	DeletedAt int64 `json:"deleted_at,omitempty"`
}

func viewOf(m storage.Monitor) monitorView {
	return monitorView{
		ID:              m.ID,
		Name:            m.Name,
		Kind:            m.Kind,
		Target:          m.Target,
		Port:            m.Port,
		Scheme:          m.Scheme,
		Path:            m.Path,
		ExpectedStatus:  m.ExpectedStatus,
		InsecureTLS:     m.InsecureTLS,
		IntervalSeconds: m.IntervalSeconds,
		TimeoutSeconds:  m.TimeoutSeconds,
		Enabled:         m.Enabled,
		Tags:            m.Tags,
		LastChecked:     m.LastChecked,
		LastOK:          m.LastOK,
		LastLatencyMS:   m.LastLatencyMS,
		LastStatusCode:  m.LastStatusCode,
		LastErrorKind:   m.LastErrorKind,
		LastError:       m.LastError,
		FailStreak:      m.FailStreak,
		Down:            m.Down,
		DownSince:       m.DownSince,
		CreatedAt:       m.CreatedAt,
		UpdatedAt:       m.UpdatedAt,
		DeletedAt:       m.DeletedAt,
	}
}

// handleListMonitors lists live monitors, or the soft-deleted ones with
// ?deleted=1.
func (s *Server) handleListMonitors(w http.ResponseWriter, r *http.Request) {
	list := s.store.ListMonitors
	if v := r.URL.Query().Get("deleted"); v == "1" || v == "true" {
		list = s.store.ListDeletedMonitors
	}
	ms, err := list(r.Context())
	if err != nil {
		s.logger.Error("list monitors", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]monitorView, 0, len(ms))
	for _, m := range ms {
		out = append(out, viewOf(m))
	}
	writeJSON(w, http.StatusOK, out)
}

// monitorRequest is the create/update body. PATCH replaces the whole monitor;
// the frontend always sends every field.
type monitorRequest struct {
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	Target          string   `json:"target"`
	Port            int      `json:"port"`
	Scheme          string   `json:"scheme"`
	Path            string   `json:"path"`
	ExpectedStatus  *int     `json:"expected_status"`
	InsecureTLS     bool     `json:"insecure_tls"`
	IntervalSeconds *int     `json:"interval_seconds"`
	TimeoutSeconds  *int     `json:"timeout_seconds"`
	Enabled         *bool    `json:"enabled"`
	Tags            []string `json:"tags"`
}

// normalize validates req and applies defaults, returning a storage.Monitor
// carrying the configuration columns only (ID/state are filled by the caller).
func (req monitorRequest) normalize(defaultInterval, defaultTimeout int) (storage.Monitor, error) {
	m := storage.Monitor{
		Name:        strings.TrimSpace(req.Name),
		Kind:        strings.ToLower(strings.TrimSpace(req.Kind)),
		Target:      strings.TrimSpace(req.Target),
		Port:        req.Port,
		Scheme:      strings.ToLower(strings.TrimSpace(req.Scheme)),
		Path:        strings.TrimSpace(req.Path),
		InsecureTLS: req.InsecureTLS,
		Tags:        normalizeTags(req.Tags),
	}
	if m.Name == "" || len(m.Name) > 128 {
		return storage.Monitor{}, fmt.Errorf("name is required and must be <= 128 chars")
	}
	if m.Kind == "" {
		m.Kind = storage.MonitorKindHTTP
	}
	switch m.Kind {
	case storage.MonitorKindICMP, storage.MonitorKindHTTP, storage.MonitorKindTCP:
	default:
		return storage.Monitor{}, fmt.Errorf("kind must be one of icmp, http, tcp")
	}
	if m.Target == "" || len(m.Target) > 253 {
		return storage.Monitor{}, fmt.Errorf("target is required and must be <= 253 chars")
	}
	if strings.ContainsAny(m.Target, " \t\r\n/") || strings.Contains(m.Target, "://") {
		return storage.Monitor{}, fmt.Errorf("target must be a bare IP or hostname (no scheme or path)")
	}
	if m.Port < 0 || m.Port > 65535 {
		return storage.Monitor{}, fmt.Errorf("port must be between 1 and 65535")
	}
	if m.Kind == storage.MonitorKindTCP && m.Port == 0 {
		return storage.Monitor{}, fmt.Errorf("a tcp check requires a port")
	}
	if m.Scheme == "" {
		m.Scheme = "https"
	}
	if m.Scheme != "http" && m.Scheme != "https" {
		return storage.Monitor{}, fmt.Errorf("scheme must be http or https")
	}
	if m.Path == "" {
		m.Path = "/"
	}
	if !strings.HasPrefix(m.Path, "/") {
		return storage.Monitor{}, fmt.Errorf("path must start with /")
	}
	if req.ExpectedStatus == nil {
		m.ExpectedStatus = 200
	} else {
		m.ExpectedStatus = *req.ExpectedStatus
	}
	if m.ExpectedStatus != 0 && (m.ExpectedStatus < 100 || m.ExpectedStatus > 599) {
		return storage.Monitor{}, fmt.Errorf("expected_status must be 0 (any 2xx/3xx) or 100-599")
	}

	m.IntervalSeconds = defaultInterval
	if req.IntervalSeconds != nil {
		m.IntervalSeconds = *req.IntervalSeconds
	}
	if m.IntervalSeconds < 10 || m.IntervalSeconds > 86400 {
		return storage.Monitor{}, fmt.Errorf("interval_seconds must be between 10 and 86400")
	}
	m.TimeoutSeconds = defaultTimeout
	if req.TimeoutSeconds != nil {
		m.TimeoutSeconds = *req.TimeoutSeconds
	}
	if m.TimeoutSeconds < 1 || m.TimeoutSeconds > 60 {
		return storage.Monitor{}, fmt.Errorf("timeout_seconds must be between 1 and 60")
	}
	if m.TimeoutSeconds >= m.IntervalSeconds {
		return storage.Monitor{}, fmt.Errorf("timeout_seconds must be less than interval_seconds")
	}
	m.Enabled = true
	if req.Enabled != nil {
		m.Enabled = *req.Enabled
	}
	return m, nil
}

// vetTarget refuses a monitor whose target is, or resolves to, a non-public
// address (loopback, private, CGNAT/Tailscale, link-local…). A monitor makes the
// server connect to its target, so without this check anyone who can create one
// can use argus-server to probe the network it sits in. It writes the 400 and
// returns false when the target is refused. The attempt is recorded in the audit
// log: someone pointing a monitor at 127.0.0.1 or a metadata address is exactly
// what the log is for.
func (s *Server) vetTarget(w http.ResponseWriter, r *http.Request, action string, m storage.Monitor) bool {
	err := netguard.CheckHost(r.Context(), s.resolver, m.Target)
	if err == nil {
		return true
	}
	if !errors.Is(err, netguard.ErrBlockedAddress) {
		// CheckHost only reports blocked addresses; anything else is unexpected.
		s.logger.Error("vet monitor target", "target", m.Target, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return false
	}
	s.auditFailed(r, action, m.Name, "blocked target "+monitorSpec(m)+": "+err.Error())
	httpError(w, http.StatusBadRequest, err.Error())
	return false
}

func (s *Server) monitorDefaults() (interval, timeout int) {
	interval, timeout = defaultMonitorInterval, defaultMonitorTimeout
	if s.monitors != nil {
		interval, timeout, _ = s.monitors.Defaults()
	}
	return interval, timeout
}

func (s *Server) handleCreateMonitor(w http.ResponseWriter, r *http.Request) {
	var req monitorRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSmallBodyBytes)).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	interval, timeout := s.monitorDefaults()
	m, err := req.normalize(interval, timeout)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.vetTarget(w, r, actionMonitorCreate, m) {
		return
	}
	now := time.Now().Unix()
	m.CreatedAt = now
	m.UpdatedAt = now
	id, err := s.store.CreateMonitor(r.Context(), m)
	if err != nil {
		s.logger.Error("create monitor", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	m.ID = id
	s.reloadMonitors()
	s.audit(r, actionMonitorCreate, monitorLabel(m), monitorSpec(m))
	writeJSON(w, http.StatusCreated, viewOf(m))
}

func (s *Server) handleUpdateMonitor(w http.ResponseWriter, r *http.Request) {
	id, ok := monitorID(r)
	if !ok {
		httpError(w, http.StatusBadRequest, "invalid monitor id")
		return
	}
	existing, found, err := s.store.GetMonitor(r.Context(), id)
	if err != nil {
		s.logger.Error("get monitor", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !found {
		httpError(w, http.StatusNotFound, "monitor not found")
		return
	}

	var req monitorRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSmallBodyBytes)).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	interval, timeout := s.monitorDefaults()
	m, err := req.normalize(interval, timeout)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	m.ID = id
	if !s.vetTarget(w, r, actionMonitorUpdate, m) {
		return
	}
	m.CreatedAt = existing.CreatedAt
	m.UpdatedAt = time.Now().Unix()
	updated, err := s.store.UpdateMonitor(r.Context(), m)
	if err != nil {
		s.logger.Error("update monitor", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !updated {
		httpError(w, http.StatusNotFound, "monitor not found")
		return
	}
	s.reloadMonitors()
	// Show before and after: re-pointing an existing monitor at a new target is
	// exactly the change worth noticing.
	detail := monitorSpec(m)
	if before := monitorSpec(existing); before != detail {
		detail = before + " → " + detail
	}
	s.audit(r, actionMonitorUpdate, monitorLabel(m), detail)

	fresh, _, err := s.store.GetMonitor(r.Context(), id)
	if err != nil {
		s.logger.Error("get monitor", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, viewOf(fresh))
}

func (s *Server) handleDeleteMonitor(w http.ResponseWriter, r *http.Request) {
	id, ok := monitorID(r)
	if !ok {
		httpError(w, http.StatusBadRequest, "invalid monitor id")
		return
	}
	// Read the monitor first so the audit entry can say what was deleted. A
	// lookup failure must not block the delete, only blur the log line.
	existing, found, _ := s.store.GetMonitor(r.Context(), id)
	if err := s.store.DeleteMonitor(r.Context(), id); err != nil {
		s.logger.Error("delete monitor", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.reloadMonitors()
	if found {
		s.audit(r, actionMonitorDelete, monitorLabel(existing), monitorSpec(existing))
	} else {
		s.audit(r, actionMonitorDelete, "#"+strconv.FormatInt(id, 10), "")
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRestoreMonitor brings a soft-deleted monitor back. The target is vetted
// again: DNS may have changed since the monitor was deleted, and a restore must
// not be a way around the rule that applies to creating one.
func (s *Server) handleRestoreMonitor(w http.ResponseWriter, r *http.Request) {
	id, ok := monitorID(r)
	if !ok {
		httpError(w, http.StatusBadRequest, "invalid monitor id")
		return
	}
	m, found, err := s.store.GetMonitorAny(r.Context(), id)
	if err != nil {
		s.logger.Error("get monitor", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !found || m.DeletedAt == 0 {
		httpError(w, http.StatusNotFound, "deleted monitor not found")
		return
	}
	if !s.vetTarget(w, r, actionMonitorRestore, m) {
		return
	}
	restored, err := s.store.RestoreMonitor(r.Context(), id)
	if err != nil {
		s.logger.Error("restore monitor", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !restored {
		httpError(w, http.StatusNotFound, "deleted monitor not found")
		return
	}
	s.reloadMonitors()
	s.audit(r, actionMonitorRestore, monitorLabel(m), monitorSpec(m))
	fresh, _, err := s.store.GetMonitor(r.Context(), id)
	if err != nil {
		s.logger.Error("get monitor", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, viewOf(fresh))
}

func (s *Server) handleMonitorDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := monitorID(r)
	if !ok {
		httpError(w, http.StatusBadRequest, "invalid monitor id")
		return
	}
	m, found, err := s.store.GetMonitor(r.Context(), id)
	if err != nil {
		s.logger.Error("get monitor", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !found {
		httpError(w, http.StatusNotFound, "monitor not found")
		return
	}
	writeJSON(w, http.StatusOK, viewOf(m))
}

// monitorCheckResponse is returned by the manual "check now" endpoint.
type monitorCheckResponse struct {
	Monitor    monitorView `json:"monitor"`
	OK         bool        `json:"ok"`
	TS         int64       `json:"ts"`
	LatencyMS  *int64      `json:"latency_ms,omitempty"`
	StatusCode *int        `json:"status_code,omitempty"`
	ErrorKind  string      `json:"error_kind,omitempty"`
	Error      string      `json:"error,omitempty"`
}

func (s *Server) handleCheckMonitor(w http.ResponseWriter, r *http.Request) {
	if s.monitors == nil {
		httpError(w, http.StatusServiceUnavailable, "monitoring is disabled")
		return
	}
	id, ok := monitorID(r)
	if !ok {
		httpError(w, http.StatusBadRequest, "invalid monitor id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 65*time.Second)
	defer cancel()
	m, res, err := s.monitors.CheckNow(ctx, id)
	if errors.Is(err, monitor.ErrNotFound) {
		httpError(w, http.StatusNotFound, "monitor not found")
		return
	}
	if err != nil {
		s.logger.Error("check monitor", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// A manual check makes the server connect to the monitor's target, so it is
	// audited with the target and the outcome.
	checkDetail := monitorSpec(m) + " → ok"
	if !res.OK {
		checkDetail = monitorSpec(m) + " → " + res.Kind
	}
	s.audit(r, actionMonitorCheck, monitorLabel(m), checkDetail)
	out := monitorCheckResponse{Monitor: viewOf(m), OK: res.OK, TS: time.Now().Unix()}
	if res.HasLatency {
		v := res.LatencyMS
		out.LatencyMS = &v
	}
	if res.HasStatus {
		v := res.StatusCode
		out.StatusCode = &v
	}
	if !res.OK {
		out.ErrorKind = res.Kind
		out.Error = res.Err
	}
	writeJSON(w, http.StatusOK, out)
}

// monitorResultsResponse is the aggregated history used by the latency chart.
type monitorResultsResponse struct {
	From          int64                  `json:"from"`
	To            int64                  `json:"to"`
	BucketSeconds int64                  `json:"bucket_seconds"`
	Points        []storage.MonitorPoint `json:"points"`
}

func (s *Server) handleMonitorResults(w http.ResponseWriter, r *http.Request) {
	id, ok := monitorID(r)
	if !ok {
		httpError(w, http.StatusBadRequest, "invalid monitor id")
		return
	}
	now := time.Now().Unix()
	to := queryInt64(r, "to", now)
	from := queryInt64(r, "from", to-6*3600)
	if from >= to {
		httpError(w, http.StatusBadRequest, "from must be before to")
		return
	}
	if to-from > 31*24*3600 {
		httpError(w, http.StatusBadRequest, "range must be <= 31 days")
		return
	}
	bucket := bucketForSpan(to - from)
	pts, err := s.store.QueryMonitorPoints(r.Context(), id, from, to, bucket)
	if err != nil {
		s.logger.Error("monitor results", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if pts == nil {
		pts = []storage.MonitorPoint{}
	}
	writeJSON(w, http.StatusOK, monitorResultsResponse{
		From: from, To: to, BucketSeconds: bucket, Points: pts,
	})
}

// handleMonitorChecks returns the newest raw probe rows for the detail table.
func (s *Server) handleMonitorChecks(w http.ResponseWriter, r *http.Request) {
	id, ok := monitorID(r)
	if !ok {
		httpError(w, http.StatusBadRequest, "invalid monitor id")
		return
	}
	limit := int(queryInt64(r, "limit", 50))
	now := time.Now().Unix()
	rows, err := s.store.QueryMonitorResults(r.Context(), id, 0, now, limit)
	if err != nil {
		s.logger.Error("monitor checks", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]monitorResultView, 0, len(rows))
	for _, row := range rows {
		out = append(out, monitorResultView{
			TS:         row.TS,
			OK:         row.OK,
			LatencyMS:  row.LatencyMS,
			StatusCode: row.StatusCode,
			ErrorKind:  row.ErrorKind,
			Error:      row.Error,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

type monitorResultView struct {
	TS         int64  `json:"ts"`
	OK         bool   `json:"ok"`
	LatencyMS  *int64 `json:"latency_ms,omitempty"`
	StatusCode *int   `json:"status_code,omitempty"`
	ErrorKind  string `json:"error_kind,omitempty"`
	Error      string `json:"error,omitempty"`
}

type incidentView struct {
	StartedAt int64  `json:"started_at"`
	EndedAt   *int64 `json:"ended_at,omitempty"`
	ErrorKind string `json:"error_kind,omitempty"`
	Error     string `json:"error,omitempty"`
}

// monitorSummaryResponse carries availability stats plus the incident list, so
// the detail page needs one request per window instead of two.
type monitorSummaryResponse struct {
	From          int64          `json:"from"`
	To            int64          `json:"to"`
	Total         int64          `json:"total"`
	OK            int64          `json:"ok"`
	HasData       bool           `json:"has_data"`
	UptimePercent float64        `json:"uptime_percent"`
	AvgLatencyMS  *float64       `json:"avg_latency_ms,omitempty"`
	P95LatencyMS  *float64       `json:"p95_latency_ms,omitempty"`
	Incidents     []incidentView `json:"incidents"`
}

func (s *Server) handleMonitorSummary(w http.ResponseWriter, r *http.Request) {
	id, ok := monitorID(r)
	if !ok {
		httpError(w, http.StatusBadRequest, "invalid monitor id")
		return
	}
	now := time.Now().Unix()
	to := queryInt64(r, "to", now)
	from := queryInt64(r, "from", to-24*3600)
	if from >= to {
		httpError(w, http.StatusBadRequest, "from must be before to")
		return
	}
	sum, err := s.store.MonitorSummary(r.Context(), id, from, to)
	if err != nil {
		s.logger.Error("monitor summary", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	incidents, err := s.store.QueryMonitorIncidents(r.Context(), id, from, to, 100)
	if err != nil {
		s.logger.Error("monitor incidents", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := monitorSummaryResponse{
		From:          sum.From,
		To:            sum.To,
		Total:         sum.Total,
		OK:            sum.OK,
		HasData:       sum.HasData,
		UptimePercent: sum.UptimePercent,
		AvgLatencyMS:  sum.AvgLatencyMS,
		P95LatencyMS:  sum.P95LatencyMS,
		Incidents:     make([]incidentView, 0, len(incidents)),
	}
	for _, inc := range incidents {
		out.Incidents = append(out.Incidents, incidentView{
			StartedAt: inc.StartedAt,
			EndedAt:   inc.EndedAt,
			ErrorKind: inc.ErrorKind,
			Error:     inc.Error,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// monitorID parses the {id} path value.
func monitorID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// queryInt64 reads an optional non-negative integer query parameter, falling
// back to def when absent or malformed.
func queryInt64(r *http.Request, name string, def int64) int64 {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return def
	}
	return n
}

// bucketForSpan mirrors the metric tiers: raw within 6h, then 5m/1h/6h buckets,
// which keeps every chart at a few hundred points.
func bucketForSpan(span int64) int64 {
	switch {
	case span <= 6*3600:
		return 0
	case span <= 24*3600:
		return 300
	case span <= 7*24*3600:
		return 3600
	default:
		return 6 * 3600
	}
}

func (s *Server) reloadMonitors() {
	if s.monitors != nil {
		s.monitors.Reload()
	}
}
