// Package monitor implements argus's external availability probing: periodic
// ICMP/TCP/HTTP checks of user-configured targets, independent of the agent
// protocol. It is a standalone module: it only depends on storage and never
// touches the agent side of the system.
package monitor

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/terobox/argus/server/netguard"
)

// Probe error kinds. They are stored with each result so the UI can show a
// short, stable label and an operator can filter on the failure class.
const (
	KindDNS         = "dns"
	KindTimeout     = "timeout"
	KindRefused     = "refused"
	KindUnreachable = "unreachable"
	KindReset       = "reset"
	KindTLS         = "tls"
	KindHTTPStatus  = "http_status"
	KindRedirect    = "redirect"
	KindPermission  = "permission"
	KindInvalid     = "invalid"
	// KindBlocked means the target resolved to, or redirected to, a non-public
	// address (loopback, private, CGNAT, link-local…) that probes may not reach.
	KindBlocked = "blocked"
	KindUnknown = "unknown"
)

// Target is a normalised probe request derived from a stored monitor.
type Target struct {
	Kind           string
	Host           string
	Port           int
	Scheme         string
	Path           string
	ExpectedStatus int
	InsecureTLS    bool
	Timeout        time.Duration
}

// Result is one probe outcome. LatencyMS is only meaningful when OK is true;
// StatusCode is only set for HTTP probes that received a response.
type Result struct {
	OK         bool
	LatencyMS  int64
	HasLatency bool
	StatusCode int
	HasStatus  bool
	Kind       string
	Err        string
}

// Prober performs probes. It is an interface so the runner can be tested with a
// deterministic fake.
type Prober interface {
	Probe(ctx context.Context, t Target) Result
}

// HTTPProber implements Prober using ICMP, TCP, or HTTP depending on the target
// kind. It holds two HTTP clients so per-monitor TLS settings do not allocate a
// new transport on every probe.
type HTTPProber struct {
	secure   *http.Client
	insecure *http.Client
	// tcpDialer serves TCP probes (the caller's context sets the deadline) and
	// httpDialer the connections behind HTTP probes and their redirects. Unless
	// private targets were explicitly allowed, both refuse non-public addresses
	// at dial time (see netguard).
	tcpDialer    *net.Dialer
	allowPrivate bool
}

// ProberOption tweaks a prober at construction.
type ProberOption func(*HTTPProber)

// AllowPrivateTargets lets the prober connect to loopback, private and other
// non-public addresses. The server never uses it: it exists so tests can probe
// httptest servers and listeners on 127.0.0.1.
func AllowPrivateTargets() ProberOption {
	return func(p *HTTPProber) { p.allowPrivate = true }
}

// NewProber returns a Prober suitable for the server's probe runner. By default
// it refuses to connect to any non-public address, whatever the stored target
// says: the check happens on the resolved address at dial time, so it also
// covers DNS rebinding, redirects, and monitors saved before the rule existed.
func NewProber(opts ...ProberOption) *HTTPProber {
	p := &HTTPProber{}
	for _, o := range opts {
		o(p)
	}
	httpDialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	p.tcpDialer = &net.Dialer{}
	if !p.allowPrivate {
		httpDialer.Control = netguard.Control
		p.tcpDialer.Control = netguard.Control
	}
	p.secure = newHTTPClient(false, httpDialer)
	p.insecure = newHTTPClient(true, httpDialer)
	return p
}

func newHTTPClient(insecureTLS bool, dialer *net.Dialer) *http.Client {
	tr := &http.Transport{
		// No Proxy: a probe checks direct reachability, and a proxy would make
		// the real destination invisible to the dial-time address check.
		DialContext:         dialer.DialContext,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 5 * time.Second,
	}
	if insecureTLS {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in per monitor
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errTooManyRedirects
			}
			return nil
		},
	}
}

var errTooManyRedirects = errors.New("stopped after 5 redirects")

// Probe runs one check against t. It never panics and always returns a Result,
// classifying the failure so the dashboard can show why a target is down.
func (p *HTTPProber) Probe(ctx context.Context, t Target) Result {
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	switch t.Kind {
	case "icmp":
		return p.probeICMP(ctx, t, timeout)
	case "tcp":
		return p.probeTCP(ctx, t)
	default:
		return p.probeHTTP(ctx, t)
	}
}

func (p *HTTPProber) probeHTTP(ctx context.Context, t Target) Result {
	scheme := t.Scheme
	if scheme == "" {
		scheme = "https"
	}
	path := t.Path
	if path == "" {
		path = "/"
	}
	u := url.URL{Scheme: scheme, Host: hostForURL(t.Host, t.Port), Path: path}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return failResult(KindInvalid, "invalid URL: "+err.Error())
	}
	req.Header.Set("User-Agent", "argus-monitor/1")

	client := p.secure
	if t.InsecureTLS {
		client = p.insecure
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		kind, msg := classifyError(err)
		if kind == KindUnknown && ctx.Err() != nil {
			kind, msg = classifyError(ctx.Err())
		}
		return failResult(kind, msg)
	}
	defer resp.Body.Close()
	// Drain a small prefix so the connection can be reused, but never read an
	// unbounded body from a target we do not control.
	_, _ = io.CopyN(io.Discard, resp.Body, 4096)

	latency := time.Since(start).Milliseconds()
	if latency < 0 {
		latency = 0
	}

	ok := false
	if t.ExpectedStatus == 0 {
		ok = resp.StatusCode >= 200 && resp.StatusCode < 400
	} else {
		ok = resp.StatusCode == t.ExpectedStatus
	}
	if !ok {
		want := strconv.Itoa(t.ExpectedStatus)
		if t.ExpectedStatus == 0 {
			want = "2xx/3xx"
		}
		return Result{
			StatusCode: resp.StatusCode,
			HasStatus:  true,
			Kind:       KindHTTPStatus,
			Err:        fmt.Sprintf("HTTP %d %s (expected %s)", resp.StatusCode, http.StatusText(resp.StatusCode), want),
		}
	}
	return Result{
		OK:         true,
		LatencyMS:  latency,
		HasLatency: true,
		StatusCode: resp.StatusCode,
		HasStatus:  true,
	}
}

func (p *HTTPProber) probeTCP(ctx context.Context, t Target) Result {
	if t.Port <= 0 || t.Port > 65535 {
		return failResult(KindInvalid, "a TCP check requires a port between 1 and 65535")
	}
	addr := net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	start := time.Now()
	conn, err := p.tcpDialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		kind, msg := classifyError(err)
		return failResult(kind, msg)
	}
	_ = conn.Close()
	latency := time.Since(start).Milliseconds()
	if latency < 0 {
		latency = 0
	}
	return Result{OK: true, LatencyMS: latency, HasLatency: true}
}

// probeICMP sends one ICMPv4 echo request over a raw socket and waits for the
// matching reply. Raw sockets need CAP_NET_RAW (Linux) or root; the systemd unit
// grants CAP_NET_RAW to the service. A permission failure is reported with an
// actionable message instead of a generic error.
func (p *HTTPProber) probeICMP(ctx context.Context, t Target, timeout time.Duration) Result {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", t.Host)
	if err != nil {
		kind, msg := classifyError(err)
		return failResult(kind, msg)
	}
	if len(ips) == 0 {
		return failResult(KindDNS, "DNS lookup returned no IPv4 address")
	}
	dst := ips[0]
	if !p.allowPrivate {
		if a, ok := netip.AddrFromSlice(dst); ok {
			if err := netguard.Check(a); err != nil {
				return failResult(KindBlocked, err.Error())
			}
		}
	}

	conn, err := net.ListenPacket("ip4:icmp", "0.0.0.0")
	if err != nil {
		if isPermission(err) {
			return failResult(KindPermission,
				"ICMP permission denied: grant CAP_NET_RAW to argus-server (see deploy/argus-server.service) or use a TCP check")
		}
		kind, msg := classifyError(err)
		return failResult(kind, msg)
	}
	defer conn.Close()

	id := randomUint16()
	seq := randomUint16()
	token := randomUint64()

	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return failResult(KindUnknown, "ICMP set deadline: "+err.Error())
	}

	// Unblock ReadFrom promptly if the caller cancels.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	start := time.Now()
	if _, err := conn.WriteTo(echoRequest(id, seq, token), &net.IPAddr{IP: dst}); err != nil {
		if ctx.Err() != nil {
			return failResult(KindTimeout, "timed out")
		}
		kind, msg := classifyError(err)
		return failResult(kind, msg)
	}

	buf := make([]byte, 1500)
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return failResult(KindTimeout, "timed out")
			}
			if isTimeout(err) {
				return failResult(KindTimeout, fmt.Sprintf("no ICMP reply within %s", timeout))
			}
			kind, msg := classifyError(err)
			return failResult(kind, msg)
		}
		pkt := stripIPv4Header(buf[:n])
		if len(pkt) < 8 {
			continue
		}
		switch pkt[0] {
		case 0: // echo reply
			if binary.BigEndian.Uint16(pkt[6:8]) == seq && len(pkt) >= 16 &&
				binary.BigEndian.Uint64(pkt[8:16]) == token {
				latency := time.Since(start).Milliseconds()
				if latency < 0 {
					latency = 0
				}
				return Result{OK: true, LatencyMS: latency, HasLatency: true}
			}
		case 3: // destination unreachable
			code := ""
			if len(pkt) > 1 {
				code = fmt.Sprintf(" (code %d)", pkt[1])
			}
			return failResult(KindUnreachable, "destination unreachable"+code)
		}
	}
}

// hostForURL renders a host and optional port as an authority suitable for a
// URL, bracketing IPv6 literals.
func hostForURL(host string, port int) string {
	if port > 0 {
		return net.JoinHostPort(host, strconv.Itoa(port))
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]"
	}
	return host
}

// stripIPv4Header removes a leading IPv4 header when the raw socket delivered
// one. Some platforms/Go versions return the full IP packet, others only the
// ICMP message; tolerating both keeps the parser portable.
func stripIPv4Header(pkt []byte) []byte {
	if len(pkt) >= 20 && pkt[0]>>4 == 4 {
		ihl := int(pkt[0]&0x0f) * 4
		if ihl >= 20 && ihl <= len(pkt) {
			return pkt[ihl:]
		}
	}
	return pkt
}

// echoRequest builds an ICMPv4 echo request with a random token in the payload.
// The token is matched on reply so unrelated ICMP traffic on the same raw socket
// is ignored.
func echoRequest(id, seq uint16, token uint64) []byte {
	payload := make([]byte, 16)
	binary.BigEndian.PutUint64(payload[0:8], token)
	copy(payload[8:], []byte("argusmon"))

	b := make([]byte, 8+len(payload))
	b[0] = 8 // echo request
	b[1] = 0
	binary.BigEndian.PutUint16(b[4:6], id)
	binary.BigEndian.PutUint16(b[6:8], seq)
	copy(b[8:], payload)
	binary.BigEndian.PutUint16(b[2:4], checksum(b))
	return b
}

// checksum is the one's-complement Internet checksum (RFC 1071).
func checksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}

func randomUint16() uint16 {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return uint16(time.Now().UnixNano())
	}
	return binary.BigEndian.Uint16(b[:])
}

func randomUint64() uint64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return uint64(time.Now().UnixNano())
	}
	return binary.BigEndian.Uint64(b[:])
}

func failResult(kind, msg string) Result {
	return Result{OK: false, Kind: kind, Err: msg}
}

// classifyError maps a Go network/TLS error to a stable kind and a readable
// reason. It is deliberately conservative: unknown errors keep their original
// text so an operator can still diagnose the target.
func classifyError(err error) (kind, msg string) {
	if err == nil {
		return KindUnknown, "unknown error"
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return KindDNS, "DNS lookup failed: " + dnsErr.Error()
	}
	switch {
	case isTimeout(err):
		return KindTimeout, "timed out"
	case errors.Is(err, syscall.ECONNREFUSED):
		return KindRefused, "connection refused"
	case errors.Is(err, syscall.ECONNRESET):
		return KindReset, "connection reset"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return KindUnreachable, "host or network unreachable"
	case errors.Is(err, errTooManyRedirects):
		return KindRedirect, err.Error()
	}
	var blocked *netguard.BlockedError
	if errors.As(err, &blocked) {
		return KindBlocked, blocked.Error()
	}

	var (
		unknownAuth x509.UnknownAuthorityError
		hostnameErr x509.HostnameError
		certInvalid x509.CertificateInvalidError
	)
	if errors.As(err, &unknownAuth) || errors.As(err, &hostnameErr) || errors.As(err, &certInvalid) {
		return KindTLS, "TLS certificate error: " + err.Error()
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "tls:") || strings.Contains(lower, "x509:") {
		return KindTLS, "TLS error: " + err.Error()
	}
	if isPermission(err) {
		return KindPermission, "permission denied: " + err.Error()
	}
	return KindUnknown, err.Error()
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func isPermission(err error) bool {
	if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "operation not permitted") || strings.Contains(lower, "permission denied")
}
