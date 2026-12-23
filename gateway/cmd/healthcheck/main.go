// Command healthcheck is the gateway image's container health probe. The
// runtime image is distroless (no shell, no curl), so compose and other
// container runtimes call this instead:
//
//	/usr/local/bin/healthcheck            GET /readyz on the port in ADDR
//	/usr/local/bin/healthcheck /livez     another path
//
// It exits 0 on a 200 and 1 otherwise, within two seconds.
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	path := "/readyz"
	if len(os.Args) > 1 {
		path = os.Args[1]
	}
	if err := probe(target(os.Getenv("ADDR"), path)); err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		os.Exit(1)
	}
}

// target is the loopback URL for the gateway's listen address (ADDR, as the
// gateway reads it; the image sets :8080).
func target(addr, path string) string {
	port := "8080"
	if addr != "" {
		if _, p, err := net.SplitHostPort(addr); err == nil && p != "" {
			port = p
		}
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return "http://127.0.0.1:" + port + path
}

func probe(url string) error {
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %d", url, resp.StatusCode)
	}
	return nil
}
