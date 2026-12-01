// Package netguard keeps the availability probes from being turned into an
// internal-network scanner (SSRF). A monitor makes argus-server connect to an
// address chosen by whoever can create monitors, so every address the server
// would connect to must be a public one.
//
// The rule is enforced twice, because each layer closes a gap the other leaves:
//
//   - CheckHost runs when a monitor is created, updated or restored. It resolves
//     the target to every A/AAAA address and rejects the monitor outright if any
//     of them is non-public, so the admin gets a clear error instead of a
//     monitor that can never work.
//   - Control is installed on the probe dialer and runs for every connection the
//     server actually makes, on the already-resolved address. A name that was
//     public at creation time but later resolves to 127.0.0.1 (DNS rebinding), a
//     redirect to an internal URL, or a monitor that predates this check are all
//     stopped here.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

// ErrBlockedAddress is matched (via errors.Is) by every rejection from this
// package.
var ErrBlockedAddress = errors.New("address is not allowed")

// BlockedError describes a rejected address. Host is the name the admin typed
// (empty when the address came from a dial), Addr the offending address.
type BlockedError struct {
	Host   string
	Addr   netip.Addr
	Reason string
}

func (e *BlockedError) Error() string {
	if !e.Addr.IsValid() {
		return "address is not allowed: " + e.Reason
	}
	if e.Host != "" && e.Host != e.Addr.String() {
		return fmt.Sprintf("%s resolves to %s, which is not a public address (%s); probing internal and non-public addresses is not allowed",
			e.Host, e.Addr, e.Reason)
	}
	return fmt.Sprintf("%s is not a public address (%s); probing internal and non-public addresses is not allowed", e.Addr, e.Reason)
}

// Is makes errors.Is(err, ErrBlockedAddress) true for any BlockedError.
func (e *BlockedError) Is(target error) bool { return target == ErrBlockedAddress }

type blockedRange struct {
	prefix netip.Prefix
	reason string
}

func mustPrefix(s string) netip.Prefix {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		panic("netguard: bad prefix " + s)
	}
	return p
}

// blockedRanges is every range a probe must never reach. The first group is the
// required set (loopback, RFC 1918, ULA, CGNAT/Tailscale, link-local); the rest
// are ranges that are equally non-public or that reach the local host:
// 0.0.0.0/8 and :: connect to this machine on Linux, multicast and 240.0.0.0/4
// (which includes the broadcast address) are never a valid unicast target.
var blockedRanges = []blockedRange{
	{mustPrefix("127.0.0.0/8"), "loopback"},
	{mustPrefix("::1/128"), "loopback"},
	{mustPrefix("10.0.0.0/8"), "private-network"},
	{mustPrefix("172.16.0.0/12"), "private-network"},
	{mustPrefix("192.168.0.0/16"), "private-network"},
	{mustPrefix("fc00::/7"), "private-network"},
	{mustPrefix("100.64.0.0/10"), "carrier-grade NAT / Tailscale"},
	{mustPrefix("169.254.0.0/16"), "link-local"},
	{mustPrefix("fe80::/10"), "link-local"},

	{mustPrefix("0.0.0.0/8"), "unspecified"},
	{mustPrefix("::/96"), "unspecified / IPv4-compatible"},
	{mustPrefix("224.0.0.0/4"), "multicast"},
	{mustPrefix("ff00::/8"), "multicast"},
	{mustPrefix("240.0.0.0/4"), "reserved"},
}

// nat64 and 6to4 embed an IPv4 address in an IPv6 one. A gateway for either
// would deliver the packet to that IPv4 address, so the embedded address is
// judged by the same rules.
var (
	nat64Prefix = mustPrefix("64:ff9b::/96")
	sixToFour   = mustPrefix("2002::/16")
)

// Check returns a *BlockedError if addr is not a public unicast address, and nil
// otherwise. IPv4-mapped IPv6 addresses (::ffff:127.0.0.1) are judged as the
// IPv4 address they carry, so they cannot be used to slip past the IPv4 rules.
func Check(addr netip.Addr) error {
	return check(addr, addr)
}

func check(orig, addr netip.Addr) error {
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() {
		return &BlockedError{Addr: orig, Reason: "invalid"}
	}
	for _, r := range blockedRanges {
		if r.prefix.Contains(addr) {
			return &BlockedError{Addr: orig, Reason: r.reason}
		}
	}
	if addr.Is6() {
		b := addr.As16()
		switch {
		case nat64Prefix.Contains(addr):
			return check(orig, netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
		case sixToFour.Contains(addr):
			return check(orig, netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
		}
	}
	return nil
}

// Resolver is the part of *net.Resolver that CheckHost needs. It is an
// interface so tests can supply fixed answers instead of touching DNS.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// lookupTimeout bounds name resolution so a slow or hostile nameserver cannot
// hold an admin request open.
const lookupTimeout = 5 * time.Second

// CheckHost reports whether host may be probed. A literal IP is judged
// directly. A name is resolved to every IPv4 and IPv6 address and rejected if
// any one of them is non-public: a name with even one internal record could be
// connected to at that address, so "mostly public" is not good enough.
//
// A name that does not resolve at all is accepted, because monitoring a host
// that is currently down (or whose DNS is broken) is a legitimate use. That is
// safe only because Control re-checks the real address on every connection.
func CheckHost(ctx context.Context, r Resolver, host string) error {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return withHost(Check(a), host)
	}
	if r == nil {
		r = net.DefaultResolver
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	addrs, err := r.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if err := Check(a); err != nil {
			return withHost(err, host)
		}
	}
	return nil
}

func withHost(err error, host string) error {
	var be *BlockedError
	if errors.As(err, &be) {
		be.Host = host
	}
	return err
}

// Control is a net.Dialer Control function. The dialer calls it with the
// already-resolved "ip:port" immediately before connecting, so it sees the
// address that will really be used — after DNS, after a redirect, and for each
// candidate address when a name has several. It fails closed: an address it
// cannot parse is refused.
func Control(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return &BlockedError{Reason: "unparseable (" + address + ")"}
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return &BlockedError{Reason: "unparseable (" + address + ")"}
	}
	return Check(a)
}
