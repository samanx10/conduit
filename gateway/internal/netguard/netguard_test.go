package netguard

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestAllows(t *testing.T) {
	office := []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16"), netip.MustParsePrefix("169.254.0.0/16")}
	public, internal, plain := Policy{}, Policy{Private: office}, Policy{Private: office, OnlyPrivate: true}
	for addr, want := range map[string][3]bool{
		"93.184.216.34":          {true, true, false},
		"2606:4700::1111":        {true, true, false},
		"10.20.3.4":              {false, true, true},
		"::ffff:10.20.3.4":       {false, true, true},
		"10.21.0.1":              {false, false, false},
		"127.0.0.1":              {false, false, false},
		"::1":                    {false, false, false},
		"::ffff:127.0.0.1":       {false, false, false},
		"169.254.169.254":        {false, false, false}, // open in Private, closed anyway
		"::ffff:169.254.169.254": {false, false, false},
		"64:ff9b::a9fe:a9fe":     {false, false, false},
		"2002:a9fe:a9fe::":       {false, false, false},
		"fe80::1":                {false, false, false},
		"fd00::1":                {false, false, false},
		"100.64.1.1":             {false, false, false},
		"0.0.0.0":                {false, false, false},
		"224.0.0.1":              {false, false, false},
	} {
		ip := netip.MustParseAddr(addr)
		if got := [3]bool{public.Allows(ip), internal.Allows(ip), plain.Allows(ip)}; got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
	}
}

func TestClientChecksTheDialledAddressAndIgnoresProxies(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()
	t.Setenv("HTTP_PROXY", srv.URL)
	if _, err := (Policy{}).Client(1, time.Second).Get(srv.URL); !errors.Is(err, ErrBlocked) || hits != 0 {
		t.Fatalf("loopback: %v, %d hits", err, hits)
	}
	resp, err := Policy{AllowAll: true}.Client(1, time.Second).Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || hits != 1 {
		t.Fatalf("redirect followed: %d after %d hits", resp.StatusCode, hits)
	}
}
