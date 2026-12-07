package api

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/terobox/argus/server/auth"
	"github.com/terobox/argus/server/storage"
)

// Audit actions recorded by the admin API. Login, logout and setup are recorded
// by the auth package (auth.ActionLogin and friends). The "<area>.<verb>" shape
// lets the dashboard group and label them.
const (
	actionNodeCreate      = "node.create"
	actionNodeDelete      = "node.delete"
	actionNodeRotateToken = "node.rotate_token"
	actionNodeUpdateCost  = "node.update_cost"
	actionMonitorCreate   = "monitor.create"
	actionMonitorUpdate   = "monitor.update"
	actionMonitorDelete   = "monitor.delete"
	actionMonitorRestore  = "monitor.restore"
	actionMonitorCheck    = "monitor.check"
	actionAlertTest       = "alert.test"
	actionSessionRevoke   = "session.revoke"
	actionSessionRevokeO  = "session.revoke_others"
)

const (
	// auditRetention is how long audit entries are kept. auditMaxRows caps the
	// table regardless of age, so a flood of failed logins cannot grow it
	// without bound.
	auditRetention = 90 * 24 * time.Hour
	auditMaxRows   = 100_000

	defaultAuditLimit = 100
	maxAuditLimit     = 500
)

// audit records a successful admin action performed by the caller of r.
func (s *Server) audit(r *http.Request, action, target, detail string) {
	s.auth.Record(r, auth.AuditEvent{Action: action, Target: target, Detail: detail})
}

// auditFailed records an admin action that was attempted but did not succeed.
func (s *Server) auditFailed(r *http.Request, action, target, detail string) {
	s.auth.Record(r, auth.AuditEvent{Action: action, Target: target, Detail: detail, Failed: true})
}

// monitorLabel names a monitor in audit entries; the id keeps the entry
// meaningful after the monitor (and its name) has been changed or deleted.
func monitorLabel(m storage.Monitor) string {
	return fmt.Sprintf("#%d %s", m.ID, m.Name)
}

// monitorSpec renders what a monitor probes, e.g. "tcp://10.0.0.1:3306". It is
// the part of a monitor an investigator needs most, because a monitor is a way
// to make the server connect somewhere.
func monitorSpec(m storage.Monitor) string {
	host := m.Target
	if m.Port > 0 {
		host = fmt.Sprintf("%s:%d", m.Target, m.Port)
	}
	switch m.Kind {
	case storage.MonitorKindHTTP:
		return fmt.Sprintf("%s://%s%s", m.Scheme, host, m.Path)
	case storage.MonitorKindTCP:
		return "tcp://" + host
	default:
		return "icmp://" + host
	}
}

// auditEntryView is the JSON shape of one audit log row.
type auditEntryView struct {
	ID        int64       `json:"id"`
	TS        int64       `json:"ts"`
	Actor     string      `json:"actor"`
	Action    string      `json:"action"`
	Target    string      `json:"target"`
	Detail    string      `json:"detail"`
	OK        bool        `json:"ok"`
	IP        string      `json:"ip"`
	Device    auth.Device `json:"device"`
	SessionID string      `json:"session_id"`
	// Current is true when the entry was made from the session viewing the log.
	Current bool `json:"current"`
}

type auditListResponse struct {
	Entries []auditEntryView `json:"entries"`
	// NextBefore is the id to pass as ?before= to fetch the next (older) page,
	// or 0 when this page reached the start of the log.
	NextBefore int64 `json:"next_before"`
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	limit := int(queryInt64(r, "limit", defaultAuditLimit))
	if limit < 1 {
		limit = defaultAuditLimit
	}
	if limit > maxAuditLimit {
		limit = maxAuditLimit
	}
	before := queryInt64(r, "before", 0)

	rows, err := s.store.ListAudit(r.Context(), before, limit)
	if err != nil {
		s.logger.Error("list audit", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	cur := auth.CurrentSessionID(r.Context())
	out := auditListResponse{Entries: make([]auditEntryView, 0, len(rows))}
	for _, e := range rows {
		out.Entries = append(out.Entries, auditEntryView{
			ID:        e.ID,
			TS:        e.TS,
			Actor:     e.Actor,
			Action:    e.Action,
			Target:    e.Target,
			Detail:    e.Detail,
			OK:        e.OK,
			IP:        e.IP,
			Device:    auth.DescribeUA(e.UserAgent),
			SessionID: e.SessionID,
			Current:   cur != "" && e.SessionID == cur,
		})
	}
	// A full page may or may not be the last one; offering a cursor either way
	// costs at most one empty fetch and never skips a row.
	if len(rows) == limit {
		out.NextBefore = rows[len(rows)-1].ID
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// sessionView is the JSON shape of one active session.
type sessionView struct {
	ID        string      `json:"id"`
	Username  string      `json:"username"`
	IP        string      `json:"ip"`
	Device    auth.Device `json:"device"`
	CreatedAt int64       `json:"created_at"`
	ExpiresAt int64       `json:"expires_at"`
	// Current marks the session making this request.
	Current bool `json:"current"`
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	list, err := s.auth.ListSessions(r.Context())
	if err != nil {
		s.logger.Error("list sessions", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	cur := auth.CurrentSessionID(r.Context())
	out := make([]sessionView, 0, len(list))
	for _, si := range list {
		out = append(out, sessionView{
			ID:        si.ID,
			Username:  si.Username,
			IP:        si.IP,
			Device:    auth.DescribeUA(si.UserAgent),
			CreatedAt: si.CreatedAt,
			ExpiresAt: si.ExpiresAt,
			Current:   si.ID == cur,
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// handleRevokeSession signs one session out. Revoking the caller's own session
// is allowed (it is a logout), so no special case is needed.
func (s *Server) handleRevokeSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	found, err := s.auth.RevokeSessionID(r.Context(), id)
	if err != nil {
		s.logger.Error("revoke session", "id", id, "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if !found {
		httpError(w, http.StatusNotFound, "session not found")
		return
	}
	s.audit(r, actionSessionRevoke, id, "")
	w.WriteHeader(http.StatusNoContent)
}

// handleRevokeOtherSessions signs out everything except the caller's session.
func (s *Server) handleRevokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	n, err := s.auth.RevokeOtherSessions(r.Context(), auth.CurrentSessionID(r.Context()))
	if err != nil {
		s.logger.Error("revoke other sessions", "err", err)
		httpError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r, actionSessionRevokeO, "", "revoked "+strconv.Itoa(n)+" session(s)")
	writeJSON(w, http.StatusOK, map[string]int{"revoked": n})
}
