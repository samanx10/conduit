// Package netguard makes HTTP clients for addresses a workspace chose: a BYOK
// provider, an MCP server. After DNS it refuses to dial loopback, private,
// link-local and similar addresses, so a URL can't aim the gateway at the
// cloud metadata service or another container.
//
// The clients never follow a redirect (a 30x would carry a credential
// somewhere else) and never use a proxy from the environment (the proxy, not
// the guard, would pick the address).
package netguard

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"
)

// ErrBlocked is a dial to an address the policy doesn't allow.
var ErrBlocked = errors.New("address not allowed")

// Policy says which addresses a client may reach. The zero value allows
// public addresses only.
type Policy struct {
	// Private are the ranges an operator opened, for servers on an internal
	// network. Link-local addresses, where cloud metadata lives, stay closed
	// whatever this says.
	Private []netip.Prefix
	// AllowAll lifts the guard (CONDUIT_DEV=1: a server on the laptop).
	AllowAll bool
	// OnlyPrivate allows nothing but the Private ranges: plain http, whose
	// credentials would cross the internet unencrypted.
	OnlyPrivate bool
}

var (
	cgnat       = netip.MustParsePrefix("100.64.0.0/10")
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
	// NAT64 and 6to4 addresses carry an IPv4 address that isn't checked here.
	embedsIPv4 = []netip.Prefix{netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("2002::/16")}
)

// Allows reports whether the policy lets a client dial ip.
func (p Policy) Allows(ip netip.Addr) bool {
	if p.AllowAll {
		return true
	}
	ip = ip.Unmap().WithZone("")
	if !ip.IsValid() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() || thisNetwork.Contains(ip) {
		return false
	}
	if slices.ContainsFunc(p.Private, func(n netip.Prefix) bool { return n.Contains(ip) }) {
		return true
	}
	if p.OnlyPrivate || ip.IsLoopback() || ip.IsPrivate() || cgnat.Contains(ip) {
		return false
	}
	return !slices.ContainsFunc(embedsIPv4, func(n netip.Prefix) bool { return n.Contains(ip) })
}

// control runs on the address actually being dialled, after DNS, so a public
// name that resolves to 127.0.0.1 is refused too.
func (p Policy) control(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrBlocked
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !p.Allows(ip) {
		return ErrBlocked
	}
	return nil
}

// Transport dials only what p allows.
func (p Policy) Transport(idlePerHost int) *http.Transport {
	d := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second, Control: p.control}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = d.DialContext
	t.TLSHandshakeTimeout = 5 * time.Second
	t.MaxIdleConnsPerHost = idlePerHost
	return t
}

// Client is an HTTP client over Transport. timeout bounds a whole request; 0
// leaves that to the request's context.
func (p Policy) Client(idlePerHost int, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: p.Transport(idlePerHost), CheckRedirect: NoRedirect}
}

// NoRedirect is a CheckRedirect that hands back the 30x itself.
func NoRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
