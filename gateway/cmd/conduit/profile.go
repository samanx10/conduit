package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// A profile is what `conduit init` leaves on this machine for `conduit mcp`:
// where the gateway is and one agent's MCP key. The key can call only what the
// agent may call and can't decide anything.
type profile struct {
	Gateway   string    `json:"gateway"`
	AgentID   string    `json:"agent_id"`
	AgentName string    `json:"agent_name"`
	Key       string    `json:"mcp_key"`
	ExpiresAt time.Time `json:"expires_at"`
}

const defaultProfile = "default"

// configDir is where profiles and backups live.
func configDir(e *env) (string, error) {
	if d := e.getenv("CONDUIT_CONFIG_DIR"); d != "" {
		return d, nil
	}
	if d := e.getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "conduit"), nil
	}
	if runtime.GOOS == "windows" {
		d, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(d, "conduit"), nil
	}
	home, err := homeDir(e)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "conduit"), nil
}

func homeDir(e *env) (string, error) {
	if h := e.getenv("HOME"); h != "" {
		return h, nil
	}
	return os.UserHomeDir()
}

func readProfiles(e *env) (map[string]profile, error) {
	dir, err := configDir(e)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "profiles.json")
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]profile{}, nil
	}
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, failErr("%s holds a key and others on this machine can read it. Run: chmod 600 %s", path, path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]profile{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, failErr("%s is not valid JSON: %v. Delete it and run conduit init again.", path, err)
	}
	return out, nil
}

func saveProfile(e *env, name string, p profile) error {
	all, err := readProfiles(e)
	if err != nil {
		return err
	}
	all[name] = p
	dir, err := configDir(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, "profiles.json"), append(raw, '\n'), 0o600)
}

// loadProfile is the named profile, ready to use.
func loadProfile(e *env, name string) (profile, error) {
	all, err := readProfiles(e)
	if err != nil {
		return profile{}, err
	}
	p, ok := all[name]
	switch {
	case !ok:
		return p, failErr("no profile named %s. Run: conduit init", name)
	case !p.ExpiresAt.IsZero() && e.now().After(p.ExpiresAt):
		return p, failErr("the key in profile %s expired. Run: conduit init", name)
	}
	return p, nil
}

// writeAtomic leaves path either as it was or holding all of data.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".conduit-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename
	if _, err := tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
