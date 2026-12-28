package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func prepareLocal(s server, cwd string, getenv func(string) string, ask func(string) (string, error)) (localDefinition, error) {
	expand := func(value string) (string, error) { return s.expand(value, getenv, ask) }
	var def localDefinition
	var err error
	def.Command, err = expand(s.command)
	if err != nil {
		return def, err
	}
	def.Dir = cwd
	if s.dir != "" {
		def.Dir, err = expand(s.dir)
		if err != nil {
			return def, err
		}
		if !filepath.IsAbs(def.Dir) {
			def.Dir = filepath.Join(cwd, def.Dir)
		}
	}
	if strings.ContainsRune(def.Command, filepath.Separator) && !filepath.IsAbs(def.Command) {
		def.Command = filepath.Join(def.Dir, def.Command)
	}
	for _, value := range s.args {
		entry, err := expand(value)
		if err != nil {
			return def, err
		}
		def.Args = append(def.Args, entry)
	}
	def.Env = map[string]string{}
	for key, value := range s.environment {
		entry, err := expand(value)
		if err != nil {
			return def, err
		}
		def.Env[key] = entry
	}
	return def, nil
}

func connectLocal(ctx context.Context, e *env, admin *client, p profile, profileName string, plan []*move) ([]*move, savedRunner, error) {
	all, err := readLocalRunners(e)
	if err != nil {
		return nil, savedRunner{}, err
	}
	r := all[profileName]
	if r.Gateway != p.Gateway || r.Agent != p.AgentID || r.Servers == nil {
		r = savedRunner{Gateway: p.Gateway, Agent: p.AgentID, Servers: map[string]localDefinition{}}
	}
	var connected []*move
	for _, m := range plan {
		if m.local == nil {
			continue
		}
		tools, complete, err := inspectLocal(ctx, *m.local)
		if err != nil {
			fmt.Fprintf(e.stdout, "  %s stays: Conduit could not list its local tools. Check its command and environment.\n", m.name)
			continue
		}
		// Stable for this entry, without sharing paths or definitions.
		src := m.entries[0].source
		h := sha256.Sum256([]byte(profileName + "|" + src.client + "|" + src.path + "|" + strings.Join(src.at, "/") + "|" + m.name))
		slug := slugFor(m.name, nil)
		slug = slug[:min(len(slug), 8)] + hex.EncodeToString(h[:4])
		var reg struct {
			Runner string `json:"runner_id"`
			Server string `json:"server_id"`
		}
		err = admin.call(ctx, http.MethodPost, "/v1/runners", nil, map[string]string{
			"agent_id": p.AgentID, "runner_name": profileName, "slug": slug, "name": m.name,
		}, nil, &reg)
		if err != nil {
			return nil, r, err
		}
		if r.ID != "" && r.ID != reg.Runner {
			return nil, r, failErr("the gateway's runner changed. Restore its profile and run init again")
		}
		r.ID = reg.Runner
		candidate := savedRunner{ID: r.ID, Gateway: r.Gateway, Agent: r.Agent, Servers: map[string]localDefinition{reg.Server: *m.local}}
		local := newLocalRunner(p, candidate, e.stderr)
		if err := local.sendTools(ctx, reg.Server, tools, complete); err != nil {
			return nil, r, err
		}
		got, err := admin.upstream(ctx, http.MethodGet, "/"+reg.Server, nil)
		if err != nil {
			return nil, r, err
		}
		m.id, m.slug, m.tools = reg.Server, got.Upstream.Slug, got.Tools
		r.Servers[reg.Server] = *m.local
		connected = append(connected, m)
	}
	if len(connected) > 0 {
		fmt.Fprintln(e.stdout, "Local tool calls are governed and audited. Programs on this machine can still reach those servers directly.")
	}
	return connected, r, nil
}

func addInitialGrants(ctx context.Context, api *client, p profile, locals []*move) ([]string, error) {
	list, err := api.agents(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(a agentDoc) bool { return a.ID == p.AgentID })
	if i < 0 {
		return nil, failErr("the agent is no longer available")
	}
	var added []string
	for _, m := range locals {
		for _, t := range m.tools {
			if t.ReviewState != "removed" {
				added = append(added, t.Name)
			}
		}
	}
	grants := append(slices.Clone(list[i].Grants), added...)
	slices.Sort(grants)
	grants = slices.Compact(grants)
	if len(grants) != len(list[i].Grants) {
		if err := api.setGrants(ctx, p.AgentID, grants); err != nil {
			return nil, err
		}
	}
	return added, nil
}

func inspectLocal(ctx context.Context, def localDefinition) ([]*sdk.Tool, bool, error) {
	p, err := startLocal(ctx, def, nil)
	if err != nil {
		return nil, false, err
	}
	defer p.stop()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return localTools(ctx, p)
}
