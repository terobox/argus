package monitor

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func targetFor(t *testing.T, srv *httptest.Server, path string, expected int) Target {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return Target{
		Kind: "http", Host: u.Hostname(), Port: port, Scheme: u.Scheme,
		Path: path, ExpectedStatus: expected, Timeout: 2 * time.Second,
	}
}

func TestProbeHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("hello"))
		case "/no-content":
			w.WriteHeader(http.StatusNoContent)
		case "/fail":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/redirect", "/redirect-ok":
			http.Redirect(w, r, "/ok", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := NewProber(AllowPrivateTargets())
	ctx := context.Background()

	t.Run("200 matches expected", func(t *testing.T) {
		res := p.Probe(ctx, targetFor(t, srv, "/ok", 200))
		if !res.OK || !res.HasLatency || !res.HasStatus || res.StatusCode != 200 {
			t.Fatalf("result = %+v", res)
		}
		if res.Err != "" || res.Kind != "" {
			t.Fatalf("unexpected failure fields: %+v", res)
		}
	})

	t.Run("status mismatch reports reason", func(t *testing.T) {
		res := p.Probe(ctx, targetFor(t, srv, "/fail", 200))
		if res.OK {
			t.Fatal("expected failure")
		}
		if res.Kind != KindHTTPStatus || !res.HasStatus || res.StatusCode != 503 {
			t.Fatalf("result = %+v", res)
		}
		if !strings.Contains(res.Err, "503") || !strings.Contains(res.Err, "expected 200") {
			t.Fatalf("error = %q", res.Err)
		}
		if res.HasLatency {
			t.Fatalf("failed probe should not carry latency: %+v", res)
		}
	})

	t.Run("expected 0 accepts 2xx", func(t *testing.T) {
		res := p.Probe(ctx, targetFor(t, srv, "/no-content", 0))
		if !res.OK || res.StatusCode != 204 {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("follows redirects", func(t *testing.T) {
		res := p.Probe(ctx, targetFor(t, srv, "/redirect", 200))
		if !res.OK || res.StatusCode != 200 {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("unknown host is a dns error", func(t *testing.T) {
		res := p.Probe(ctx, Target{
			Kind: "http", Host: "does-not-exist.invalid", Scheme: "http",
			Path: "/", ExpectedStatus: 200, Timeout: 2 * time.Second,
		})
		if res.OK || res.Kind != KindDNS {
			t.Fatalf("result = %+v", res)
		}
	})
}

func TestProbeRedirectLimit(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+"/loop", http.StatusFound)
	}))
	defer srv.Close()

	res := NewProber(AllowPrivateTargets()).Probe(context.Background(), targetFor(t, srv, "/loop", 200))
	if res.OK || res.Kind != KindRedirect {
		t.Fatalf("result = %+v, want redirect error", res)
	}
}

func TestProbeTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	p := NewProber(AllowPrivateTargets())
	res := p.Probe(context.Background(), Target{
		Kind: "tcp", Host: "127.0.0.1", Port: addr.Port, Timeout: 2 * time.Second,
	})
	if !res.OK || !res.HasLatency {
		t.Fatalf("open port result = %+v", res)
	}

	// Close the listener and reuse its port: the dial should be refused.
	port := addr.Port
	ln.Close()
	res = p.Probe(context.Background(), Target{
		Kind: "tcp", Host: "127.0.0.1", Port: port, Timeout: 2 * time.Second,
	})
	if res.OK || res.Kind != KindRefused {
		t.Fatalf("closed port result = %+v, want refused", res)
	}

	res = p.Probe(context.Background(), Target{Kind: "tcp", Host: "127.0.0.1", Timeout: time.Second})
	if res.OK || res.Kind != KindInvalid {
		t.Fatalf("missing port result = %+v", res)
	}
}

func TestProbeICMPLoopback(t *testing.T) {
	res := NewProber(AllowPrivateTargets()).Probe(context.Background(), Target{
		Kind: "icmp", Host: "127.0.0.1", Timeout: 2 * time.Second,
	})
	switch {
	case res.OK:
	case res.Kind == KindPermission:
		t.Skip("raw ICMP sockets not permitted in this environment")
	default:
		t.Fatalf("loopback ICMP failed: %+v", res)
	}
}

func TestEchoRequestChecksum(t *testing.T) {
	msg := echoRequest(0x1234, 0x5678, 0xdeadbeefcafebabe)
	if len(msg) != 8+16 {
		t.Fatalf("len = %d, want 24", len(msg))
	}
	if msg[0] != 8 {
		t.Fatalf("type = %d, want 8", msg[0])
	}
	if checksum(msg) != 0 {
		t.Fatalf("checksum of a complete message = %#x, want 0", checksum(msg))
	}
}

func TestStripIPv4Header(t *testing.T) {
	pkt := make([]byte, 20+8)
	pkt[0] = 0x45 // IPv4, 5 words
	copy(pkt[20:], []byte{0, 0, 0, 0, 0, 0, 0, 0})
	if got := stripIPv4Header(pkt); len(got) != 8 {
		t.Fatalf("stripped len = %d, want 8", len(got))
	}

	bare := []byte{0, 0, 0, 0, 0, 0, 0, 0}
	if got := stripIPv4Header(bare); len(got) != len(bare) {
		t.Fatalf("bare ICMP message was altered: %v", got)
	}

	badIHL := make([]byte, 16)
	badIHL[0] = 0x4f // claims a 60-byte header, longer than the packet
	if got := stripIPv4Header(badIHL); len(got) != len(badIHL) {
		t.Fatalf("oversized header should be left alone: %v", got)
	}
}

func TestHostForURL(t *testing.T) {
	tests := []struct {
		host string
		port int
		want string
	}{
		{"example.com", 0, "example.com"},
		{"example.com", 8443, "example.com:8443"},
		{"10.0.0.1", 0, "10.0.0.1"},
		{"::1", 0, "[::1]"},
		{"::1", 443, "[::1]:443"},
	}
	for _, tt := range tests {
		if got := hostForURL(tt.host, tt.port); got != tt.want {
			t.Errorf("hostForURL(%q, %d) = %q, want %q", tt.host, tt.port, got, tt.want)
		}
	}
}

func TestClassifyError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"dns", &net.DNSError{Err: "no such host", Name: "x.invalid"}, KindDNS},
		{"deadline", context.DeadlineExceeded, KindTimeout},
		{"refused", syscall.ECONNREFUSED, KindRefused},
		{"reset", syscall.ECONNRESET, KindReset},
		{"unreachable", syscall.EHOSTUNREACH, KindUnreachable},
		{"permission", syscall.EPERM, KindPermission},
		{"redirect", errTooManyRedirects, KindRedirect},
		{"unknown", errors.New("boom"), KindUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kind, msg := classifyError(tt.err)
			if kind != tt.want {
				t.Fatalf("kind = %q, want %q (msg %q)", kind, tt.want, msg)
			}
			if msg == "" {
				t.Fatal("empty message")
			}
		})
	}
}

// TestDefaultProberRefusesNonPublicTargets pins the SSRF rule at the dial layer:
// a prober built the way the server builds it must not connect to loopback, even
// though a real listener is sitting there.
func TestDefaultProberRefusesNonPublicTargets(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the HTTP handler was reached; the dial should have been refused")
	}))
	defer srv.Close()

	p := NewProber()
	for _, tt := range []struct {
		name string
		tgt  Target
	}{
		{"tcp loopback", Target{Kind: "tcp", Host: "127.0.0.1", Port: port, Timeout: 2 * time.Second}},
		{"tcp private", Target{Kind: "tcp", Host: "10.0.0.100", Port: 3306, Timeout: 2 * time.Second}},
		{"tcp cgnat", Target{Kind: "tcp", Host: "100.100.100.100", Port: 80, Timeout: 2 * time.Second}},
		{"tcp link-local", Target{Kind: "tcp", Host: "169.254.169.254", Port: 80, Timeout: 2 * time.Second}},
		{"tcp localhost name", Target{Kind: "tcp", Host: "localhost", Port: port, Timeout: 2 * time.Second}},
		{"http loopback", targetFor(t, srv, "/", 200)},
		{"icmp loopback", Target{Kind: "icmp", Host: "127.0.0.1", Timeout: 2 * time.Second}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res := p.Probe(context.Background(), tt.tgt)
			if res.OK {
				t.Fatalf("probe succeeded, want it blocked: %+v", res)
			}
			if res.Kind != KindBlocked {
				t.Fatalf("kind = %q (%s), want %q", res.Kind, res.Err, KindBlocked)
			}
		})
	}
}
