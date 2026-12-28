package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// openBrowser shows url in the person's browser; the URL is printed either way.
var openBrowser = func(url string) {
	name, args := "xdg-open", []string{url}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	}
	cmd := exec.Command(name, args...)
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
}

// login signs in from the browser and returns a client holding the 15 minute
// key, which stays in memory.
func login(ctx context.Context, e *env, base string) (*client, error) {
	cl := newAPI(base, "")
	host, _ := os.Hostname()
	var start struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURL string `json:"verification_url"`
		Interval        int    `json:"interval"`
		ExpiresIn       int    `json:"expires_in"`
	}
	if err := cl.call(ctx, "POST", "/v1/cli/logins", nil, map[string]string{"client_name": host}, nil, &start); err != nil {
		return nil, fmt.Errorf("start the sign-in: %w", err)
	}
	fmt.Fprintf(e.stderr, "Approve this sign-in in your browser. Check that the code there is %s\n  %s\n", start.UserCode, start.VerificationURL)
	openBrowser(start.VerificationURL)

	interval := time.Duration(max(start.Interval, 1)) * time.Second
	deadline := e.now().Add(time.Duration(start.ExpiresIn) * time.Second)
	for e.now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}
		var got struct {
			Key string `json:"api_key"`
		}
		err := cl.call(ctx, "POST", "/v1/cli/token", nil, map[string]string{"device_code": start.DeviceCode}, nil, &got)
		var refused *apiError
		switch {
		case err == nil:
			fmt.Fprintln(e.stderr, "Signed in.")
			return newAPI(base, got.Key), nil
		case !errors.As(err, &refused):
			return nil, err
		case refused.Code == "authorization_pending":
		case refused.Code == "slow_down":
			interval += time.Second
		default:
			return nil, failErr("%s", refused.Error())
		}
	}
	return nil, failErr("nobody approved the sign-in in time. Run conduit init again.")
}
