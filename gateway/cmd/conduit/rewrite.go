package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The client configs init changes are backed up first, so --undo can put them
// back. An undo restores only a file that is still as init left it.

type backup struct {
	Path   string      `json:"path"`
	Copy   string      `json:"copy"`
	Before string      `json:"before_sha256"`
	After  string      `json:"after_sha256"`
	Mode   os.FileMode `json:"mode"`
}

const backupIndex = "index.json"

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type fileEdit struct {
	path          string
	before, after []byte
	mode          os.FileMode
	removed       []string
}

// planEdits is each client file's new content.
func planEdits(exe, profileName string, plan []*move) ([]*fileEdit, error) {
	entry := map[string]any{"command": exe, "args": []string{"mcp", "--profile", profileName}}
	var edits []*fileEdit
	seen := map[string]*fileEdit{}
	// One file can hold several objects of servers (~/.claude.json).
	type place struct {
		src    source
		remove []string
	}
	var places []*place
	for _, m := range plan {
		for _, s := range m.entries {
			i := slices.IndexFunc(places, func(p *place) bool { return p.src.path == s.source.path && slices.Equal(p.src.at, s.source.at) })
			if i < 0 {
				places = append(places, &place{src: s.source})
				i = len(places) - 1
			}
			places[i].remove = append(places[i].remove, s.name)
		}
	}
	for _, p := range places {
		f := seen[p.src.path]
		if f == nil {
			info, err := os.Stat(p.src.path)
			if err != nil {
				return nil, err
			}
			raw, err := os.ReadFile(p.src.path)
			if err != nil {
				return nil, err
			}
			f = &fileEdit{path: p.src.path, before: raw, after: raw, mode: info.Mode().Perm()}
			seen[p.src.path], edits = f, append(edits, f)
		}
		list, err := readSource(p.src)
		if err != nil {
			return nil, err
		}
		name := "conduit"
		if slices.ContainsFunc(list, func(s server) bool { return s.name == name && !s.ours() && !slices.Contains(p.remove, name) }) {
			name = "conduit-gateway" // the person's own entry keeps its name
		}
		if f.after, err = editServers(f.after, p.src.at, p.remove, name, entry); err != nil {
			return nil, fmt.Errorf("%s: %w", p.src.path, err)
		}
		f.removed = append(f.removed, p.remove...)
	}
	return edits, nil
}

func rewrite(e *env, profileName string, plan []*move) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// The absolute path: desktop apps rarely have the shell's PATH.
	edits, err := planEdits(exe, profileName, plan)
	if err != nil {
		return err
	}
	dir, err := configDir(e)
	if err != nil {
		return err
	}
	dir = filepath.Join(dir, "backups", fmt.Sprintf("%020d", e.now().UnixNano()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var index []backup
	for i, f := range edits {
		b := backup{Path: f.path, Copy: fmt.Sprintf("%d.json", i), Before: digest(f.before), After: digest(f.after), Mode: f.mode}
		if err := writeAtomic(filepath.Join(dir, b.Copy), f.before, 0o600); err != nil {
			return err
		}
		index = append(index, b)
	}
	raw, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	// Written before any client file, so an interrupted run can be undone.
	if err := writeAtomic(filepath.Join(dir, backupIndex), raw, 0o600); err != nil {
		return err
	}
	for _, f := range edits {
		now, err := os.ReadFile(f.path)
		if err != nil {
			return err
		}
		if !bytes.Equal(now, f.before) {
			return failErr("%s changed while conduit init was running, so it was left alone. Run conduit init again.", f.path)
		}
		// A symlinked config stays a symlink.
		target, err := filepath.EvalSymlinks(f.path)
		if err != nil {
			return err
		}
		if err := writeAtomic(target, f.after, f.mode); err != nil {
			return fmt.Errorf("write %s: %w. Undo what was changed with: conduit init --undo", f.path, err)
		}
		// Names only: entries can hold credentials.
		fmt.Fprintf(e.stdout, "Updated %s: removed %s, added conduit.\n", f.path, strings.Join(f.removed, ", "))
	}
	fmt.Fprintf(e.stdout, "Backups are in %s. Undo with: conduit init --undo\n", dir)
	return nil
}

func undoInit(e *env) error {
	dir, err := configDir(e)
	if err != nil {
		return err
	}
	root := filepath.Join(dir, "backups")
	runs, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, run := range slices.Backward(runs) {
		index := filepath.Join(root, run.Name(), backupIndex)
		raw, err := os.ReadFile(index)
		if errors.Is(err, fs.ErrNotExist) {
			continue // undone already, or interrupted before anything changed
		}
		if err != nil {
			return err
		}
		var list []backup
		if err := json.Unmarshal(raw, &list); err != nil {
			return err
		}
		kept := 0
		for _, b := range list {
			now, err := os.ReadFile(b.Path)
			if err != nil {
				return err
			}
			switch digest(now) {
			case b.Before: // never written
			case b.After:
				old, err := os.ReadFile(filepath.Join(root, run.Name(), b.Copy))
				if err != nil {
					return err
				}
				target, err := filepath.EvalSymlinks(b.Path)
				if err != nil {
					return err
				}
				if err := writeAtomic(target, old, b.Mode); err != nil {
					return err
				}
				fmt.Fprintf(e.stdout, "Restored %s.\n", b.Path)
			default:
				kept++
				fmt.Fprintf(e.stdout, "%s changed since, so it was left alone. Its earlier content is in %s.\n",
					b.Path, filepath.Join(root, run.Name(), b.Copy))
			}
		}
		if kept == 0 {
			if err := os.Rename(index, index+".undone"); err != nil {
				return err
			}
		}
		fmt.Fprintln(e.stdout, "The servers, agent and grants are still in Conduit.")
		return nil
	}
	fmt.Fprintln(e.stdout, "There is nothing to undo.")
	return nil
}
