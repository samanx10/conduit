package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type localProcess struct {
	session *sdk.ClientSession
	stop    func()
}

// startLocal only accepts a definition read from this machine. Discard
// stderr: a server can print its environment or credentials there.
func startLocal(ctx context.Context, def localDefinition, changed func()) (*localProcess, error) {
	if def.Command == "" || strings.ContainsRune(def.Command, 0) {
		return nil, errors.New("invalid local command")
	}
	cmd := exec.Command(def.Command, def.Args...)
	cmd.Dir = def.Dir
	cmd.Env = localEnv(def.Env)
	cmd.Stderr = io.Discard
	configureLocalProcess(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = stdout.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	kill, err := manageLocalProcess(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	stop := sync.OnceFunc(func() {
		_ = stdin.Close()
		kill()
		_ = cmd.Wait()
	})
	client := sdk.NewClient(&sdk.Implementation{Name: "conduit-local", Version: buildVersion()}, &sdk.ClientOptions{
		Capabilities:   &sdk.ClientCapabilities{},
		MultiRoundTrip: &sdk.MultiRoundTripOptions{Disabled: true},
		ToolListChangedHandler: func(context.Context, *sdk.ToolListChangedRequest) {
			if changed != nil {
				changed()
			}
		},
	})
	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	session, err := client.Connect(initCtx, &sdk.IOTransport{Reader: stdout, Writer: stdin, MaxLineLength: 4 << 20}, nil)
	if err != nil {
		stop()
		return nil, err
	}
	p := &localProcess{session: session, stop: stop}
	go func() { _ = session.Wait(); stop() }()
	return p, nil
}

func localEnv(extra map[string]string) []string {
	// Keep the platform's basic process environment, with any explicitly
	// configured values overriding it. Do not inherit ambient credentials.
	keys := []string{"HOME", "USER", "LOGNAME", "SHELL", "PATH", "TERM", "TMPDIR", "TMP", "TEMP", "LANG", "LC_ALL",
		"USERPROFILE", "USERNAME", "APPDATA", "LOCALAPPDATA", "SYSTEMROOT", "WINDIR", "PATHEXT", "COMSPEC", "SYSTEMDRIVE"}
	values := map[string]string{}
	for _, key := range keys {
		if value, ok := os.LookupEnv(key); ok {
			values[key] = value
		}
	}
	for key, value := range extra {
		for inherited := range values {
			if strings.EqualFold(inherited, key) {
				delete(values, inherited)
			}
		}
		values[key] = value
	}
	out := make([]string, 0, len(values))
	for key, value := range values {
		out = append(out, key+"="+value)
	}
	slices.Sort(out)
	return out
}
