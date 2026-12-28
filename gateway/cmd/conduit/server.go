package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
)

const serverUsage = "server set-credential NAME [--from-env VARIABLE]"

// cmdServer is the one thing a file can't say about an MCP server: its
// credential. It is read from stdin or an environment variable, never from an
// argument, which would stay in shell history and the process list.
func cmdServer(ctx context.Context, e *env, args []string) error {
	if len(args) < 2 || args[0] != "set-credential" || strings.HasPrefix(args[1], "-") {
		return usageErr("usage: conduit %s", serverUsage)
	}
	name := args[1]
	fs := newFlags(e, "server", serverUsage)
	fromEnv := fs.String("from-env", "", "read the header's value from this environment variable instead of stdin")
	var remote remoteFlags
	addRemoteFlags(fs, &remote)
	if err := parseFlags(fs, args[2:]); err != nil {
		return err
	}
	cl, err := newClient(e, remote)
	if err != nil {
		return err
	}
	servers, err := cl.servers(ctx)
	if err != nil {
		return reportAPIError(e, err, nil, "list servers")
	}
	var found *serverDoc
	for i := range servers {
		if servers[i].Slug == name {
			found = &servers[i]
		}
	}
	switch {
	case found == nil:
		return failErr("this workspace has no MCP server named %s. Connect it with conduit apply or on the Tools page.", name)
	case found.AuthHeader == nil:
		return failErr("server %s takes no credential. Set auth: {kind: header, header: Authorization} on it and apply first.", name)
	}
	value, err := readCredential(e, *fromEnv, *found.AuthHeader)
	if err != nil {
		return err
	}
	srv, err := cl.setCredential(ctx, found.ID, *found.AuthHeader, value)
	if err != nil {
		return reportAPIError(e, err, nil, "save the credential")
	}
	if srv.Status != "ok" {
		why := srv.Status
		if srv.LastError != nil {
			why = *srv.LastError
		}
		return failErr("saved the credential, but server %s could not be read: %s", name, why)
	}
	fmt.Fprintf(e.stdout, "Saved. %s: %s, %d waiting for review.\n", name, plural(srv.Tools, "tool"), srv.NeedReview)
	return nil
}

func readCredential(e *env, variable, header string) (string, error) {
	if variable != "" {
		v := strings.TrimSpace(e.getenv(variable))
		if v == "" {
			return "", usageErr("%s is empty or not set.", variable)
		}
		return v, nil
	}
	var raw []byte
	var err error
	if f, ok := e.stdin.(*os.File); ok && e.stdinTTY {
		fmt.Fprintf(e.stderr, "Value of the %s header (for a token, usually \"Bearer <token>\"): ", header)
		raw, err = term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(e.stderr)
	} else {
		raw, err = io.ReadAll(io.LimitReader(e.stdin, 16<<10))
	}
	if err != nil {
		return "", failErr("reading the credential: %v", err)
	}
	v := strings.TrimSpace(string(raw))
	if v == "" {
		return "", usageErr("no value given. Type it when asked, pipe it in, or use --from-env.")
	}
	return v, nil
}
