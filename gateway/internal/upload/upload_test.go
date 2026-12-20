package upload

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidate(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		head     string
		wantMime string
		wantErr  bool
	}{
		{"markdown", "Runbook.md", "# Title\nbody", "text/markdown", false},
		{"markdown long ext", "notes.MARKDOWN", "hello", "text/markdown", false},
		{"text", "notes.txt", "plain text", "text/plain", false},
		{"pdf", "report.pdf", "%PDF-1.7\n...", "application/pdf", false},
		{"pdf without magic", "report.pdf", "<html>", "", true},
		{"exe renamed to txt", "setup.txt", "MZ\x90\x00\x03", "", true},
		{"latin-1 text", "notes.txt", "caf\xe9 au lait", "", true},
		{"utf-8 cut mid rune", "notes.md", "caf\xc3", "text/markdown", false},
		{"docx", "brief.docx", "PK\x03\x04", "", true},
		{"no extension", "README", "text", "", true},
		{"empty", "empty.md", "", "", true},
		{"html", "page.html", "<html>", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, err := Validate(tc.filename, []byte(tc.head))
			if tc.wantErr {
				var inv ErrInvalid
				if !errors.As(err, &inv) {
					t.Fatalf("want ErrInvalid, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if kind.Mime != tc.wantMime {
				t.Fatalf("mime %q, want %q", kind.Mime, tc.wantMime)
			}
		})
	}
}

func TestTitle(t *testing.T) {
	cases := map[string]string{
		"runbook-vpn.md":         "Runbook vpn",
		"../../etc/passwd.txt":   "Passwd",
		"expense_policy_2026.md": "Expense policy 2026",
		".md":                    "Untitled",
	}
	for in, want := range cases {
		if got := Title(in); got != want {
			t.Errorf("Title(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLocalStorage(t *testing.T) {
	ctx := context.Background()
	st, err := NewLocalStorage(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uri, err := st.Put(ctx, "acme/abc.md", strings.NewReader("# hi"))
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(uri) {
		t.Fatalf("uri %q must be absolute: the worker opens it from another cwd", uri)
	}
	if b, _ := os.ReadFile(uri); string(b) != "# hi" {
		t.Fatalf("stored %q", b)
	}
	if _, err := st.Put(ctx, "acme/abc.md", strings.NewReader("again")); err == nil {
		t.Fatal("a second put to the same key must not overwrite")
	}
	if _, err := st.Put(ctx, "../escape.md", strings.NewReader("x")); err == nil {
		t.Fatal("a key outside the directory must be refused")
	}
	if err := st.Delete(ctx, "/etc/hosts"); err == nil {
		t.Fatal("delete outside the directory must be refused")
	}
	if err := st.Delete(ctx, uri); err != nil {
		t.Fatal(err)
	}
}
