package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/terobox/argus/pkg/protocol"
)

const (
	macChrome = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36"
	winEdge   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36 Edg/157.0.0.0"
)

// loginAs logs in with a specific User-Agent and peer address, so tests can tell
// two devices apart.
func loginAs(t *testing.T, h http.Handler, ua, remote string) (cookie, csrf string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": "admin", "password": "secret"})
	req := httptest.NewRequest(http.MethodPost, protocol.LoginPath, bytes.NewReader(body))
	req.Header.Set("User-Agent", ua)
	req.RemoteAddr = remote
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("login = %d, body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return rr.Result().Cookies()[0].Value, resp.CSRF
}

// doFrom is doJSON from a specific device: it sets the User-Agent and the TCP
// peer address, which the audit log records per request.
func doFrom(t *testing.T, h http.Handler, ua, remote, method, path, cookie, csrf string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("User-Agent", ua)
	req.RemoteAddr = remote
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "argus_session", Value: cookie})
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func listAudit(t *testing.T, h http.Handler, cookie, query string) auditListResponse {
	t.Helper()
	rr := doJSON(t, h, http.MethodGet, protocol.AuditPath+query, cookie, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list audit = %d, body=%s", rr.Code, rr.Body.String())
	}
	var out auditListResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode audit: %v", err)
	}
	return out
}

func TestAuditRequiresAdmin(t *testing.T) {
	srv, _ := newTestServer(t)
	h := srv.Handler()
	for _, p := range []struct{ method, path string }{
		{http.MethodGet, protocol.AuditPath},
		{http.MethodGet, protocol.SessionsPath},
		{http.MethodDelete, protocol.SessionsPath},
		{http.MethodDelete, "/api/v1/sessions/0123456789abcdef"},
	} {
		rr := doJSON(t, h, p.method, p.path, "", "", nil)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without session = %d, want 401", p.method, p.path, rr.Code)
		}
	}
}

func TestAdminActionsAreAudited(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()
	cookie, csrf := loginAs(t, h, macChrome, "192.0.2.10:4000")
	// Every action below comes from the same Mac.
	do := func(method, path string, body any) *httptest.ResponseRecorder {
		return doFrom(t, h, macChrome, "192.0.2.10:4000", method, path, cookie, csrf, body)
	}

	// Node create + token rotation + delete.
	rr := do(http.MethodPost, protocol.NodesPath, map[string]any{"node_id": "audc15", "tags": []string{"prod"}})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create node = %d", rr.Code)
	}
	var created createNodeResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &created)
	if rr := do(http.MethodPost, "/api/v1/nodes/audc15/token", nil); rr.Code != http.StatusOK {
		t.Fatalf("rotate = %d", rr.Code)
	}
	if rr := do(http.MethodDelete, protocol.NodesPath, map[string]string{"node_id": "audc15"}); rr.Code != http.StatusNoContent {
		t.Fatalf("delete node = %d", rr.Code)
	}

	// Monitor create (TCP, so the target is visible) + retarget + delete.
	body := map[string]any{"name": "db", "kind": "tcp", "target": "93.184.216.34", "port": 3306}
	rr = do(http.MethodPost, protocol.MonitorsPath, body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create monitor = %d, body=%s", rr.Code, rr.Body.String())
	}
	mon := decodeMonitor(t, rr.Body.Bytes())
	body["target"] = "8.8.8.8"
	if rr := do(http.MethodPatch, "/api/v1/monitors/"+itoa(mon.ID), body); rr.Code != http.StatusOK {
		t.Fatalf("update monitor = %d, body=%s", rr.Code, rr.Body.String())
	}
	if rr := do(http.MethodDelete, "/api/v1/monitors/"+itoa(mon.ID), nil); rr.Code != http.StatusNoContent {
		t.Fatalf("delete monitor = %d", rr.Code)
	}

	out := listAudit(t, h, cookie, "")
	// Newest first.
	var actions []string
	for _, e := range out.Entries {
		actions = append(actions, e.Action)
	}
	want := []string{"monitor.delete", "monitor.update", "monitor.create", "node.delete", "node.rotate_token", "node.create", "auth.login"}
	if strings.Join(actions, ",") != strings.Join(want, ",") {
		t.Fatalf("actions = %v, want %v", actions, want)
	}

	byAction := map[string]auditEntryView{}
	for _, e := range out.Entries {
		byAction[e.Action] = e
	}
	if e := byAction["monitor.update"]; e.Detail != "tcp://93.184.216.34:3306 → tcp://8.8.8.8:3306" {
		t.Errorf("update detail = %q, want before → after", e.Detail)
	}
	if e := byAction["monitor.create"]; e.Detail != "tcp://93.184.216.34:3306" || e.Target != "#"+itoa(mon.ID)+" db" {
		t.Errorf("create entry = %+v", e)
	}
	if e := byAction["node.create"]; e.Target != "audc15" || e.Detail != "tags: prod" {
		t.Errorf("node.create entry = %+v", e)
	}
	for _, e := range out.Entries {
		if e.Actor != "admin" || !e.OK {
			t.Errorf("entry %s: actor %q ok %v", e.Action, e.Actor, e.OK)
		}
		if e.IP != "192.0.2.10" || e.Device.Label != "Chrome 157 · macOS" || !e.Current {
			t.Errorf("entry %s: ip %q device %q current %v", e.Action, e.IP, e.Device.Label, e.Current)
		}
	}

	// The log must never contain a node token, whether created or rotated.
	raw := doJSON(t, h, http.MethodGet, protocol.AuditPath, cookie, "", nil).Body.String()
	if created.Token == "" || strings.Contains(raw, created.Token) {
		t.Fatalf("audit output leaks the node token (token %q)", created.Token)
	}
}

func TestAuditPaging(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()
	cookie, csrf := loginAs(t, h, macChrome, "192.0.2.10:4000")
	for _, id := range []string{"n1", "n2", "n3", "n4"} {
		if rr := doJSON(t, h, http.MethodPost, protocol.NodesPath, cookie, csrf, map[string]any{"node_id": id}); rr.Code != http.StatusCreated {
			t.Fatalf("create %s = %d", id, rr.Code)
		}
	}

	// 5 rows total (login + 4 creates), page size 2.
	p1 := listAudit(t, h, cookie, "?limit=2")
	if len(p1.Entries) != 2 || p1.NextBefore == 0 || p1.Entries[0].Target != "n4" {
		t.Fatalf("page1 = %+v", p1)
	}
	p2 := listAudit(t, h, cookie, "?limit=2&before="+itoa(p1.NextBefore))
	if len(p2.Entries) != 2 || p2.Entries[0].Target != "n2" {
		t.Fatalf("page2 = %+v", p2)
	}
	p3 := listAudit(t, h, cookie, "?limit=2&before="+itoa(p2.NextBefore))
	if len(p3.Entries) != 1 || p3.Entries[0].Action != "auth.login" || p3.NextBefore != 0 {
		t.Fatalf("page3 = %+v", p3)
	}
}

func TestSessionsListAndRevoke(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()
	macCookie, macCSRF := loginAs(t, h, macChrome, "192.0.2.10:4000")
	winCookie, _ := loginAs(t, h, winEdge, "198.51.100.20:4000")

	list := func() []sessionView {
		rr := doJSON(t, h, http.MethodGet, protocol.SessionsPath, macCookie, "", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("list sessions = %d", rr.Code)
		}
		var out []sessionView
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	got := list()
	if len(got) != 2 {
		t.Fatalf("sessions = %+v, want 2", got)
	}
	var winID string
	for _, s := range got {
		switch s.Device.Label {
		case "Chrome 157 · macOS":
			if !s.Current || s.IP != "192.0.2.10" {
				t.Errorf("mac session = %+v, want current from 192.0.2.10", s)
			}
		case "Edge 157 · Windows":
			if s.Current || s.IP != "198.51.100.20" {
				t.Errorf("win session = %+v, want non-current from 198.51.100.20", s)
			}
			winID = s.ID
		default:
			t.Errorf("unexpected device %q", s.Device.Label)
		}
	}
	if winID == "" {
		t.Fatal("windows session not listed")
	}

	// Revocation needs CSRF.
	if rr := doJSON(t, h, http.MethodDelete, "/api/v1/sessions/"+winID, macCookie, "", nil); rr.Code != http.StatusForbidden {
		t.Fatalf("revoke without csrf = %d, want 403", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodDelete, "/api/v1/sessions/ffffffffffffffff", macCookie, macCSRF, nil); rr.Code != http.StatusNotFound {
		t.Fatalf("revoke unknown = %d, want 404", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodDelete, "/api/v1/sessions/"+winID, macCookie, macCSRF, nil); rr.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d, want 204", rr.Code)
	}
	// The revoked device is signed out immediately, even though its session was
	// cached in memory.
	if rr := doJSON(t, h, http.MethodGet, protocol.AuditPath, winCookie, "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session still works: %d", rr.Code)
	}
	if got := list(); len(got) != 1 || !got[0].Current {
		t.Fatalf("after revoke = %+v, want only the current session", got)
	}

	// "Sign out everywhere else".
	otherCookie, _ := loginAs(t, h, winEdge, "198.51.100.21:4000")
	rr := doJSON(t, h, http.MethodDelete, protocol.SessionsPath, macCookie, macCSRF, nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"revoked":1`) {
		t.Fatalf("revoke others = %d, body=%s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodGet, protocol.AuditPath, otherCookie, "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("other session survived: %d", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodGet, protocol.AuditPath, macCookie, "", nil); rr.Code != http.StatusOK {
		t.Fatalf("own session was revoked: %d", rr.Code)
	}

	// Both revocations are themselves audited.
	var actions []string
	for _, e := range listAudit(t, h, macCookie, "").Entries {
		actions = append(actions, e.Action)
	}
	joined := strings.Join(actions, ",")
	if !strings.Contains(joined, "session.revoke_others") || !strings.Contains(joined, "session.revoke") {
		t.Fatalf("actions = %v, want session revocations recorded", actions)
	}
}

func TestLogoutIsAudited(t *testing.T) {
	srv, store := newTestServer(t)
	seedAdmin(t, store, "admin", "secret")
	h := srv.Handler()
	cookie, _ := loginAs(t, h, macChrome, "192.0.2.10:4000")
	other, _ := loginAs(t, h, winEdge, "198.51.100.20:4000")

	if rr := doFrom(t, h, macChrome, "192.0.2.10:4000", http.MethodPost, protocol.LogoutPath, cookie, "", nil); rr.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", rr.Code)
	}
	entries := listAudit(t, h, other, "").Entries
	if len(entries) == 0 || entries[0].Action != "auth.logout" || entries[0].Actor != "admin" || entries[0].Device.Label != "Chrome 157 · macOS" {
		t.Fatalf("latest entry = %+v, want the logout from the mac", entries)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
