package embed

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// HTTP clients. Neither follows a redirect: a 30x from a BYOK base URL could
// turn a POST carrying a key into a request to somewhere else.
//
// GuardedHTTP is for a workspace's own provider (BYOK): after DNS it refuses
// to dial loopback, private, link-local and similar addresses, so a base_url
// can't aim the gateway (or the worker) at the metadata service or another
// container. It is the same guard as the answer providers'
// (internal/answer/providers.go).
//
// LocalHTTP is for the operator's EMBEDDER_URL, which is private by design
// (a compose service, a sidecar in the same pod). Keep-alive matters there:
// one query is one round trip, and a fresh TCP connection would double it.
var (
	defaultHTTP = GuardedHTTP(false)
	// LocalHTTP is shared so every query reuses its pooled connections.
	LocalHTTP = newClient(nil, 64)
)

var errBlockedAddr = errors.New("address not allowed")

// GuardedHTTP returns the BYOK client; allowInternal lifts the address guard
// (CONDUIT_DEV=1, a provider on the laptop).
func GuardedHTTP(allowInternal bool) *http.Client {
	if allowInternal {
		return newClient(nil, 8)
	}
	return newClient(refuseInternal, 8)
}

func newClient(control func(network, address string, c syscall.RawConn) error, idlePerHost int) *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second, Control: control}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = d.DialContext
	t.MaxIdleConnsPerHost = idlePerHost
	return &http.Client{
		Timeout:       60 * time.Second,
		Transport:     t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var (
	cgnat       = netip.MustParsePrefix("100.64.0.0/10")
	thisNetwork = netip.MustParsePrefix("0.0.0.0/8")
)

// refuseInternal runs on the address actually being dialled, after DNS, so a
// public name that resolves to 127.0.0.1 is refused too.
func refuseInternal(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errBlockedAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || internalAddr(ip.Unmap()) {
		return errBlockedAddr
	}
	return nil
}

func internalAddr(ip netip.Addr) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() ||
		cgnat.Contains(ip) || thisNetwork.Contains(ip)
}
