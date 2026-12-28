package config

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// Upstreams is the block for workspaces' own MCP servers.
type Upstreams struct {
	// Enabled is the off switch (UPSTREAMS_ENABLED=0): no server is called or
	// synced and its tools are not offered. What is stored stays.
	Enabled bool
	// Private are the internal ranges workspaces' servers may be on
	// (UPSTREAM_ALLOW_PRIVATE_CIDRS, comma-separated). Every workspace of this
	// gateway can then reach them: open only what all of them may see.
	Private []netip.Prefix
	// SyncInterval is how often each server's tools are read again
	// (UPSTREAM_SYNC_INTERVAL, default 15m).
	SyncInterval time.Duration
	// CallTimeout bounds one tool call (UPSTREAM_CALL_TIMEOUT, default 25s;
	// under the 30 s an approved call has).
	CallTimeout time.Duration
	// MaxServers is how many a workspace may connect (TENANT_MAX_UPSTREAMS, default 20).
	MaxServers int
}

func loadUpstreams(c *Config) error {
	u := Upstreams{Enabled: env("UPSTREAMS_ENABLED", "1") != "0"}
	for _, v := range strings.Split(env("UPSTREAM_ALLOW_PRIVATE_CIDRS", ""), ",") {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		p, err := netip.ParsePrefix(v)
		if err != nil {
			return fmt.Errorf("UPSTREAM_ALLOW_PRIVATE_CIDRS: %q is not a range such as 10.20.0.0/16", v)
		}
		u.Private = append(u.Private, p.Masked())
	}
	var err error
	if u.SyncInterval, err = time.ParseDuration(env("UPSTREAM_SYNC_INTERVAL", "15m")); err != nil || u.SyncInterval < time.Minute || u.SyncInterval > 24*time.Hour {
		return fmt.Errorf("UPSTREAM_SYNC_INTERVAL must be a duration between 1m and 24h")
	}
	if u.CallTimeout, err = time.ParseDuration(env("UPSTREAM_CALL_TIMEOUT", "25s")); err != nil || u.CallTimeout < time.Second || u.CallTimeout > 28*time.Second {
		return fmt.Errorf("UPSTREAM_CALL_TIMEOUT must be a duration between 1s and 28s")
	}
	if u.MaxServers, err = strconv.Atoi(env("TENANT_MAX_UPSTREAMS", "20")); err != nil || u.MaxServers < 1 || u.MaxServers > 200 {
		return fmt.Errorf("TENANT_MAX_UPSTREAMS must be a number between 1 and 200")
	}
	c.Upstreams = u
	return nil
}
