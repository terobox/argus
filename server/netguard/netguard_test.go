package netguard

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	blocked := []string{
		// required set
		"127.0.0.1", "127.255.255.254", "::1",
		"10.0.0.1", "10.255.255.255", "172.16.0.1", "172.31.255.255", "192.168.0.1", "192.168.255.255",
		"fc00::1", "fd12:3456::1",
		"100.64.0.1", "100.127.255.255", "100.100.100.100",
		"169.254.169.254", "169.254.0.1", "fe80::1", "febf::1",
		// same-host / non-unicast
		"0.0.0.0", "0.1.2.3", "::", "224.0.0.1", "239.255.255.255", "ff02::1", "255.255.255.255", "240.0.0.1",
		// IPv4 hidden inside IPv6
		"::ffff:127.0.0.1", "::ffff:10.0.0.5", "::ffff:169.254.169.254",
		"64:ff9b::7f00:1", "64:ff9b::a00:1", "2002:7f00:1::1", "2002:c0a8:101::1",
	}
	for _, s := range blocked {
		t.Run("blocked "+s, func(t *testing.T) {
			err := Check(netip.MustParseAddr(s))
			if err == nil {
				t.Fatalf("Check(%s) = nil, want blocked", s)
			}
			if !errors.Is(err, ErrBlockedAddress) {
				t.Fatalf("Check(%s) error %v does not match ErrBlockedAddress", s, err)
			}
		})
	}

	allowed := []string{
		"1.1.1.1", "8.8.8.8", "136.243.90.126", "89.117.59.21",
		// just outside the blocked ranges
		"172.15.255.255", "172.32.0.1", "100.63.255.255", "100.128.0.1", "169.253.255.255", "169.255.0.1",
		"11.0.0.1", "9.255.255.255", "192.167.255.255", "192.169.0.1", "126.255.255.255", "128.0.0.1",
		"2606:4700:4700::1111", "2001:4860:4860::8888", "::ffff:8.8.8.8", "64:ff9b::808:808", "2002:808:808::1",
	}
	for _, s := range allowed {
		t.Run("allowed "+s, func(t *testing.T) {
			if err := Check(netip.MustParseAddr(s)); err != nil {
				t.Fatalf("Check(%s) = %v, want allowed", s, err)
			}
		})
	}
}

func TestCheckIgnoresZone(t *testing.T) {
	if err := Check(netip.MustParseAddr("fe80::1%eth0")); err == nil {
		t.Fatal("link-local with zone must still be blocked")
	}
}

type fakeResolver map[string][]string

func (f fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	ips, ok := f[host]
	if !ok {
		return nil, errors.New("no such host")
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, s := range ips {
		out = append(out, netip.MustParseAddr(s))
	}
	return out, nil
}

func TestCheckHost(t *testing.T) {
	r := fakeResolver{
		"public.example":   {"93.184.216.34"},
		"dual.example":     {"93.184.216.34", "2606:2800:220:1::1"},
		"internal.example": {"10.0.0.5"},
		"mixed.example":    {"93.184.216.34", "127.0.0.1"}, // one bad record is enough
		"v6only.example":   {"93.184.216.34", "fd00::1"},   // bad AAAA hidden behind a good A
		"metadata.example": {"169.254.169.254"},            //nolint
		"ts.example":       {"100.100.100.100"},
		"mapped.example":   {"::ffff:192.168.1.1"},
	}
	tests := []struct {
		host    string
		blocked bool
	}{
		{"8.8.8.8", false},
		{"2606:4700:4700::1111", false},
		{"public.example", false},
		{"dual.example", false},
		{"unresolvable.example", false}, // down hosts may be monitored; Control guards the dial

		{"127.0.0.1", true},
		{"::1", true},
		{"10.1.2.3", true},
		{"172.20.0.1", true},
		{"192.168.1.1", true},
		{"fd00::1", true},
		{"100.64.0.9", true},
		{"169.254.169.254", true},
		{"fe80::1", true},
		{"internal.example", true},
		{"mixed.example", true},
		{"v6only.example", true},
		{"metadata.example", true},
		{"ts.example", true},
		{"mapped.example", true},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			err := CheckHost(context.Background(), r, tt.host)
			if tt.blocked && !errors.Is(err, ErrBlockedAddress) {
				t.Fatalf("CheckHost(%q) = %v, want blocked", tt.host, err)
			}
			if !tt.blocked && err != nil {
				t.Fatalf("CheckHost(%q) = %v, want allowed", tt.host, err)
			}
		})
	}
}

func TestBlockedErrorMessageNamesHostAndAddress(t *testing.T) {
	err := CheckHost(context.Background(), fakeResolver{"db.example": {"10.0.0.5"}}, "db.example")
	msg := err.Error()
	for _, want := range []string{"db.example", "10.0.0.5", "private-network"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q missing %q", msg, want)
		}
	}
}

func TestControl(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:80", "[::1]:443", "10.0.0.1:3306", "100.64.0.1:22", "[fe80::1]:1", "169.254.169.254:80"} {
		if err := Control("tcp", addr, nil); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("Control(%q) = %v, want blocked", addr, err)
		}
	}
	for _, addr := range []string{"8.8.8.8:53", "[2606:4700:4700::1111]:443"} {
		if err := Control("tcp", addr, nil); err != nil {
			t.Errorf("Control(%q) = %v, want allowed", addr, err)
		}
	}
	// Fail closed on anything it cannot parse.
	for _, addr := range []string{"nonsense", "example.com:80", ""} {
		if err := Control("tcp", addr, nil); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("Control(%q) = %v, want refused", addr, err)
		}
	}
}
