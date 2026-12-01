package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/terobox/argus/pkg/protocol"
)

// stubResolver answers DNS lookups from a fixed table. A name that is not in the
// table resolves to a public address, so ordinary tests behave as if DNS works;
// "nxdomain.example" fails to resolve.
type stubResolver map[string][]string

func (s stubResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if host == "nxdomain.example" {
		return nil, errors.New("no such host")
	}
	ips, ok := s[host]
	if !ok {
		ips = []string{"93.184.216.34"}
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		out = append(out, netip.MustParseAddr(ip))
	}
	return out, nil
}

var ssrfDNS = stubResolver{
	"localhost":        {"127.0.0.1", "::1"},
	"internal.example": {"10.0.0.5"},
	"tailnet.example":  {"100.100.100.100"},
	"metadata.example": {"169.254.169.254"},
	"mixed.example":    {"93.184.216.34", "127.0.0.1"},
	"v6ula.example":    {"93.184.216.34", "fd00::1"},
	"mapped.example":   {"::ffff:192.168.0.9"},
}

func monitorBody(kind, target string) map[string]any {
	b := map[string]any{"name": "t", "kind": kind, "target": target}
	if kind == "tcp" {
		b["port"] = 3306
	}
	return b
}

func ssrfServer(t *testing.T) (h http.Handler, cookie, csrf string, srv *Server) {
	t.Helper()
	srv, store := newTestServer(t)
	srv.SetResolver(ssrfDNS)
	seedAdmin(t, store, "admin", "secret")
	h = srv.Handler()
	cookie, csrf = login(t, h, "admin", "secret")
	return h, cookie, csrf, srv
}

func TestMonitorCreateRefusesNonPublicTargets(t *testing.T) {
	h, cookie, csrf, srv := ssrfServer(t)

	blocked := []string{
		// loopback
		"127.0.0.1", "127.1.2.3", "::1", "localhost",
		// RFC 1918 and ULA
		"10.0.0.100", "172.16.5.5", "172.31.255.255", "192.168.1.1", "fd00::1", "fc00::1",
		// CGNAT / Tailscale
		"100.64.0.1", "100.100.100.100", "100.127.255.255",
		// link-local, incl. the cloud metadata address
		"169.254.169.254", "169.254.0.1", "fe80::1",
		// same host / hidden in IPv6
		"0.0.0.0", "::", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		// names whose records include a non-public address
		"internal.example", "tailnet.example", "metadata.example", "mixed.example", "v6ula.example", "mapped.example",
	}
	for _, kind := range []string{"tcp", "http", "icmp"} {
		for _, target := range blocked {
			t.Run(kind+" "+target, func(t *testing.T) {
				rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, monitorBody(kind, target))
				if rr.Code != http.StatusBadRequest {
					t.Fatalf("create %s %q = %d, want 400 (body %s)", kind, target, rr.Code, rr.Body.String())
				}
				if !strings.Contains(rr.Body.String(), "not allowed") {
					t.Fatalf("error %q does not explain the refusal", rr.Body.String())
				}
			})
		}
	}

	ms, err := srv.store.ListMonitors(context.Background())
	if err != nil || len(ms) != 0 {
		t.Fatalf("monitors after refused creates = %+v, err %v; want none", ms, err)
	}
}

func TestMonitorCreateAllowsPublicTargets(t *testing.T) {
	h, cookie, csrf, _ := ssrfServer(t)
	for _, target := range []string{
		"136.243.90.126", "8.8.8.8", "2606:4700:4700::1111", "example.org",
		"172.15.0.1", "172.32.0.1", "100.63.0.1", "100.128.0.1", // just outside the blocked ranges
		"nxdomain.example", // a host that is down may still be monitored; the dial is guarded
	} {
		rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, monitorBody("tcp", target))
		if rr.Code != http.StatusCreated {
			t.Errorf("create %q = %d, want 201 (body %s)", target, rr.Code, rr.Body.String())
		}
	}
}

func TestMonitorUpdateRefusesNonPublicTargets(t *testing.T) {
	h, cookie, csrf, srv := ssrfServer(t)
	rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, monitorBody("tcp", "136.243.90.126"))
	if rr.Code != http.StatusCreated {
		t.Fatalf("create = %d", rr.Code)
	}
	m := decodeMonitor(t, rr.Body.Bytes())
	path := "/api/v1/monitors/" + itoa(m.ID)

	// Re-pointing an existing monitor must be vetted exactly like creating one.
	for _, target := range []string{"127.0.0.1", "10.0.0.100", "100.64.0.1", "169.254.169.254", "internal.example", "mixed.example"} {
		rr := doJSON(t, h, http.MethodPatch, path, cookie, csrf, monitorBody("tcp", target))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("patch to %q = %d, want 400", target, rr.Code)
		}
	}
	got, _, _ := srv.store.GetMonitor(context.Background(), m.ID)
	if got.Target != "136.243.90.126" {
		t.Fatalf("target changed to %q despite refused updates", got.Target)
	}

	if rr := doJSON(t, h, http.MethodPatch, path, cookie, csrf, monitorBody("tcp", "8.8.8.8")); rr.Code != http.StatusOK {
		t.Fatalf("patch to a public target = %d, want 200 (body %s)", rr.Code, rr.Body.String())
	}
}

func TestRefusedTargetsAreAudited(t *testing.T) {
	h, cookie, csrf, _ := ssrfServer(t)
	rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, monitorBody("tcp", "10.0.0.100"))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("create = %d", rr.Code)
	}
	entries := listAudit(t, h, cookie, "").Entries
	if len(entries) == 0 {
		t.Fatal("no audit entries")
	}
	e := entries[0]
	if e.Action != "monitor.create" || e.OK || !strings.Contains(e.Detail, "tcp://10.0.0.100:3306") || !strings.Contains(e.Detail, "private-network") {
		t.Fatalf("latest entry = %+v, want a failed monitor.create naming the blocked target", e)
	}
}

func TestMonitorSoftDeleteAndRestoreAPI(t *testing.T) {
	h, cookie, csrf, srv := ssrfServer(t)
	rr := doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, monitorBody("tcp", "8.8.8.8"))
	m := decodeMonitor(t, rr.Body.Bytes())
	base := "/api/v1/monitors/" + itoa(m.ID)

	list := func(query string) []monitorView {
		rr := doJSON(t, h, http.MethodGet, protocol.MonitorsPath+query, cookie, "", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("list%s = %d", query, rr.Code)
		}
		var out []monitorView
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if rr := doJSON(t, h, http.MethodDelete, base, cookie, csrf, nil); rr.Code != http.StatusNoContent {
		t.Fatalf("delete = %d", rr.Code)
	}
	if got := list(""); len(got) != 0 {
		t.Fatalf("live list after delete = %+v, want empty", got)
	}
	deleted := list("?deleted=1")
	if len(deleted) != 1 || deleted[0].ID != m.ID || deleted[0].DeletedAt == 0 || deleted[0].Target != "8.8.8.8" {
		t.Fatalf("deleted list = %+v", deleted)
	}

	// A deleted monitor is inert: no detail, edit or manual check.
	if rr := doJSON(t, h, http.MethodGet, base, cookie, "", nil); rr.Code != http.StatusNotFound {
		t.Errorf("detail of deleted = %d, want 404", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodPatch, base, cookie, csrf, monitorBody("tcp", "8.8.4.4")); rr.Code != http.StatusNotFound {
		t.Errorf("patch of deleted = %d, want 404", rr.Code)
	}

	// Restore needs auth + CSRF, and only applies to a deleted monitor.
	if rr := doJSON(t, h, http.MethodPost, base+"/restore", "", csrf, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("restore without session = %d, want 401", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodPost, base+"/restore", cookie, "", nil); rr.Code != http.StatusForbidden {
		t.Errorf("restore without csrf = %d, want 403", rr.Code)
	}

	// If DNS now points the target somewhere internal, restore is refused and the
	// monitor stays deleted. (Use a name-based monitor for this.)
	rr = doJSON(t, h, http.MethodPost, protocol.MonitorsPath, cookie, csrf, monitorBody("tcp", "flip.example"))
	if rr.Code != http.StatusCreated {
		t.Fatalf("create flip = %d", rr.Code)
	}
	flip := decodeMonitor(t, rr.Body.Bytes())
	flipPath := "/api/v1/monitors/" + itoa(flip.ID)
	doJSON(t, h, http.MethodDelete, flipPath, cookie, csrf, nil)
	srv.SetResolver(stubResolver{"flip.example": {"10.0.0.7"}})
	if rr := doJSON(t, h, http.MethodPost, flipPath+"/restore", cookie, csrf, nil); rr.Code != http.StatusBadRequest {
		t.Fatalf("restore into an internal address = %d, want 400", rr.Code)
	}
	if got := list("?deleted=1"); len(got) != 2 {
		t.Fatalf("deleted list = %d entries, want both still deleted", len(got))
	}
	srv.SetResolver(ssrfDNS)

	// Normal restore.
	rr = doJSON(t, h, http.MethodPost, base+"/restore", cookie, csrf, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("restore = %d, body=%s", rr.Code, rr.Body.String())
	}
	if got := decodeMonitor(t, rr.Body.Bytes()); got.ID != m.ID || got.DeletedAt != 0 {
		t.Fatalf("restored = %+v", got)
	}
	if got := list(""); len(got) != 1 || got[0].ID != m.ID {
		t.Fatalf("live list after restore = %+v", got)
	}
	if rr := doJSON(t, h, http.MethodPost, base+"/restore", cookie, csrf, nil); rr.Code != http.StatusNotFound {
		t.Errorf("restoring a live monitor = %d, want 404", rr.Code)
	}

	var actions []string
	for _, e := range listAudit(t, h, cookie, "").Entries {
		if strings.HasPrefix(e.Action, "monitor.") {
			actions = append(actions, e.Action)
		}
	}
	joined := strings.Join(actions, ",")
	for _, want := range []string{"monitor.delete", "monitor.restore"} {
		if !strings.Contains(joined, want) {
			t.Errorf("audit actions %v missing %s", actions, want)
		}
	}
}
