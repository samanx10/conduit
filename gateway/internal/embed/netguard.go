package embed

import (
	"net/http"
	"time"

	"github.com/samanx10/conduit/gateway/internal/netguard"
)

// HTTP clients. Neither follows a redirect: a 30x from a BYOK base URL could
// turn a POST carrying a key into a request to somewhere else.
//
// GuardedHTTP is for a workspace's own provider (BYOK): it dials public
// addresses only (internal/netguard).
//
// LocalHTTP is for the operator's EMBEDDER_URL, which is private by design
// (a compose service, a sidecar in the same pod). Keep-alive matters there:
// one query is one round trip, and a fresh TCP connection would double it.
var (
	defaultHTTP = GuardedHTTP(false)
	// LocalHTTP is shared so every query reuses its pooled connections.
	LocalHTTP = netguard.Policy{AllowAll: true}.Client(64, clientTimeout)
)

const clientTimeout = 60 * time.Second

// GuardedHTTP returns the BYOK client; allowInternal lifts the address guard
// (CONDUIT_DEV=1, a provider on the laptop).
func GuardedHTTP(allowInternal bool) *http.Client {
	return netguard.Policy{AllowAll: allowInternal}.Client(8, clientTimeout)
}
