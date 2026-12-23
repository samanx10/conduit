// Package upload validates uploaded documents and stores their bytes.
//
// The bytes go through Storage, a deliberately small interface with two
// implementations, chosen by STORAGE: LocalStorage (the default, a directory
// the worker can also see) and S3Storage (any S3-compatible bucket: AWS S3,
// Cloudflare R2, MinIO, GCS through its interoperability API). What the worker
// sees is the returned URI, written into documents.source_uri: an absolute
// path for local disk, s3://bucket/key for a bucket. ingest/ingest/storage.py
// reads both.
package upload

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kind is an accepted document type.
type Kind struct {
	Ext  string
	Mime string
}

var kinds = map[string]Kind{
	".pdf":      {".pdf", "application/pdf"},
	".md":       {".md", "text/markdown"},
	".markdown": {".md", "text/markdown"},
	".txt":      {".txt", "text/plain"},
}

// ErrInvalid is a caller error: the reason is safe to return verbatim.
type ErrInvalid struct{ Reason string }

func (e ErrInvalid) Error() string { return e.Reason }

// SniffLen is how many leading bytes Validate needs.
const SniffLen = 512

// Validate decides from the file name and the first bytes whether a file is
// one of the accepted kinds. The extension picks the kind and the content
// must agree with it: a PDF must start with the PDF magic, and text must be
// UTF-8 with no NUL bytes. The browser's Content-Type is ignored, because the
// client chooses it.
func Validate(filename string, head []byte) (Kind, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	kind, ok := kinds[ext]
	if !ok {
		return Kind{}, ErrInvalid{"only .pdf, .md and .txt files are accepted"}
	}
	if len(head) == 0 {
		return Kind{}, ErrInvalid{"the file is empty"}
	}
	if kind.Ext == ".pdf" {
		if !bytes.HasPrefix(head, []byte("%PDF-")) {
			return Kind{}, ErrInvalid{"the file is not a PDF"}
		}
		return kind, nil
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return Kind{}, ErrInvalid{"the file is not text"}
	}
	// The sniffed prefix may end inside a multi-byte rune; trim up to three
	// trailing bytes before checking.
	check := head
	for i := 0; i < 3 && len(check) > 0 && !utf8.Valid(check); i++ {
		check = check[:len(check)-1]
	}
	if !utf8.Valid(check) {
		return Kind{}, ErrInvalid{"text files must be UTF-8"}
	}
	return kind, nil
}

// Title derives a document title from a file name, the way ingest.seed does.
func Title(filename string) string {
	base := filepath.Base(filename)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	stem = strings.TrimSpace(strings.NewReplacer("-", " ", "_", " ").Replace(stem))
	if stem == "" {
		return "Untitled"
	}
	// File names arrive as arbitrary bytes. Work in runes, so a name that
	// starts with a non-ASCII letter ("événement") or whose 200-byte cut lands
	// inside a character doesn't become invalid UTF-8, which Postgres refuses.
	stem = strings.ToValidUTF8(stem, "\uFFFD")
	if len(stem) > 200 {
		cut := 200
		for cut > 0 && !utf8.RuneStart(stem[cut]) {
			cut--
		}
		stem = stem[:cut]
	}
	first, size := utf8.DecodeRuneInString(stem)
	return string(unicode.ToUpper(first)) + stem[size:]
}

// Storage holds uploaded bytes.
type Storage interface {
	// Put stores r under key and returns the URI the worker reads from.
	Put(ctx context.Context, key string, r io.Reader) (string, error)
	// Delete removes what Put stored. An object that is already gone is not
	// an error, so a retried delete succeeds. A URI this storage did not write
	// (a seeded corpus file, another bucket) is ErrForeignURI and is left alone.
	Delete(ctx context.Context, uri string) error
}

// ErrForeignURI: the URI is not one this storage wrote, so there is nothing of
// ours to delete. Seeded documents point into the repository's corpus.
var ErrForeignURI = errors.New("not an object this storage wrote")

// LocalStorage writes under a directory on this machine. The worker must see
// the same directory (same host, or a shared volume in compose).
type LocalStorage struct{ Dir string }

func NewLocalStorage(dir string) (*LocalStorage, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("upload dir: %w", err)
	}
	return &LocalStorage{Dir: abs}, nil
}

func (l *LocalStorage) Put(_ context.Context, key string, r io.Reader) (string, error) {
	path := filepath.Join(l.Dir, filepath.FromSlash(key))
	// Keys are built by the gateway (tenant/uuid.ext), never from the client's
	// file name, but check anyway: a key must not leave the directory.
	if !strings.HasPrefix(path, l.Dir+string(filepath.Separator)) {
		return "", errors.New("storage key escapes the upload directory")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

func (l *LocalStorage) Delete(_ context.Context, uri string) error {
	if !strings.HasPrefix(uri, l.Dir+string(filepath.Separator)) || filepath.Clean(uri) != uri {
		return fmt.Errorf("%w: not a file in the upload directory", ErrForeignURI)
	}
	if err := os.Remove(uri); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
