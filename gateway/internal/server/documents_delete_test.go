package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pgvector/pgvector-go"

	"github.com/samanx10/conduit/gateway/internal/embed"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/testdb"
	"github.com/samanx10/conduit/gateway/internal/upload"
)

// readyDoc stores a file through the harness's storage and inserts a ready
// document with one chunk per text, the way the worker leaves it.
func readyDoc(t *testing.T, h harness, tenant, title string, texts ...string) (docID, uri string, chunkIDs []int64) {
	t.Helper()
	ctx := context.Background()
	pool := testdb.Open(t)
	uri, err := h.s.rt.Storage.Put(ctx, tenant+"/"+randomID()+".md", strings.NewReader(strings.Join(texts, "\n\n")))
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO documents (tenant_id, title, source_uri, mime, status, size_bytes)
		VALUES ($1, $2, $3, 'text/markdown', 'ready', 100) RETURNING id`, tenant, title, uri).Scan(&docID); err != nil {
		t.Fatal(err)
	}
	emb := embed.NewHashing(768)
	for i, text := range texts {
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO chunks (tenant_id, document_id, ord, text, embedding)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			tenant, docID, i, text, pgvector.NewVector(emb.EmbedOne(text))).Scan(&id); err != nil {
			t.Fatal(err)
		}
		chunkIDs = append(chunkIDs, id)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ingest_jobs (document_id, status) VALUES ($1, 'done')`, docID); err != nil {
		t.Fatal(err)
	}
	return docID, uri, chunkIDs
}

// A deleted document is gone from every read at once: the listing, search in
// each mode, the debugger, answers and their citations, and get_passage. Its
// stored file is gone, and the trace says who deleted it.
func TestDeleteDocumentRemovesItEverywhere(t *testing.T) {
	h := newHarness(t, 1<<20)
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "delete_http")
	docID, uri, chunkIDs := readyDoc(t, h, tenant, "Zeppelin policy",
		"Zeppelin hangar access needs a blue badge and a signed logbook entry.",
		"Zeppelin maintenance windows are Tuesdays from 02:00 to 04:00 UTC.")
	keep, _, _ := readyDoc(t, h, tenant, "Other", "Unrelated note about the cafeteria menu.")

	reads := func() map[string]string {
		out := map[string]string{}
		for _, mode := range []string{"vector", "keyword", "hybrid"} {
			out["search "+mode] = h.do(t, tenant, http.MethodPost, "/v1/search",
				strings.NewReader(`{"query":"zeppelin hangar badge","mode":"`+mode+`"}`), "application/json").Body.String()
		}
		out["debug"] = h.do(t, tenant, http.MethodPost, "/v1/search/debug",
			strings.NewReader(`{"query":"zeppelin hangar badge"}`), "application/json").Body.String()
		out["answer"] = h.do(t, tenant, http.MethodPost, "/v1/answer",
			strings.NewReader(`{"question":"What do I need for zeppelin hangar access?"}`), "application/json").Body.String()
		out["documents"] = h.do(t, tenant, http.MethodGet, "/v1/documents", nil, "").Body.String()
		return out
	}
	for name, body := range reads() {
		if !strings.Contains(body, docID) {
			t.Fatalf("before delete, %s does not show the document: %s", name, body)
		}
	}

	rec := h.do(t, tenant, http.MethodDelete, "/v1/documents/"+docID, nil, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete status %d: %s", rec.Code, rec.Body)
	}
	for name, body := range reads() {
		if strings.Contains(body, docID) {
			t.Fatalf("after delete, %s still shows the document: %s", name, body)
		}
	}
	if !strings.Contains(reads()["documents"], keep) {
		t.Fatal("deleting one document removed another")
	}
	scope := retrieval.Scope{Tenant: tenant}
	for _, id := range chunkIDs {
		if _, err := h.s.repo.Passage(context.Background(), scope, retrieval.ChunkID(id)); !errors.Is(err, retrieval.ErrNotFound) {
			t.Fatalf("get_passage still returns chunk %d: %v", id, err)
		}
	}
	if _, err := os.Stat(uri); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stored file still on disk: %v", err)
	}
	var actor string
	var outbox int
	_ = pool.QueryRow(context.Background(), `SELECT actor FROM document_deletions WHERE document_id = $1`, docID).Scan(&actor)
	_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM storage_deletions WHERE source_uri = $1`, uri).Scan(&outbox)
	if actor != "user_1" || outbox != 0 {
		t.Fatalf("trace actor %q, outbox rows %d; want user_1 and 0", actor, outbox)
	}
}

func TestDeleteDocumentIsScoped(t *testing.T) {
	h := newHarness(t, 1<<20)
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "delete_scope")
	other := testdb.Tenant(t, pool, "delete_scope_other")
	docID, uri, _ := readyDoc(t, h, tenant, "Mine", "Some text that belongs to the first tenant.")

	cases := []struct {
		name, token, path string
		want              int
	}{
		{"another tenant", h.token(t, other), "/v1/documents/" + docID, http.StatusNotFound},
		{"unknown id", h.token(t, tenant), "/v1/documents/00000000-0000-0000-0000-000000000000", http.StatusNotFound},
		{"not a uuid", h.token(t, tenant), "/v1/documents/' OR 1=1 --", http.StatusNotFound},
		{"demo sign-in", h.tokenAs(t, tenant, "anon", "demo"), "/v1/documents/" + docID, http.StatusForbidden},
		{"no tenant", h.token(t, ""), "/v1/documents/" + docID, http.StatusForbidden},
	}
	for _, tc := range cases {
		path := strings.ReplaceAll(tc.path, " ", "%20")
		rec := h.doAs(t, tc.token, http.MethodDelete, path, nil, "")
		if rec.Code != tc.want {
			t.Fatalf("%s: status %d, want %d: %s", tc.name, rec.Code, tc.want, rec.Body)
		}
	}
	// Another tenant's 404 reads exactly like an id that never existed.
	a := h.doAs(t, h.token(t, other), http.MethodDelete, "/v1/documents/"+docID, nil, "").Body.String()
	b := h.doAs(t, h.token(t, other), http.MethodDelete, "/v1/documents/00000000-0000-0000-0000-000000000000", nil, "").Body.String()
	if a != b {
		t.Fatalf("404 bodies differ: %q vs %q", a, b)
	}
	if _, err := os.Stat(uri); err != nil {
		t.Fatal("a refused delete removed the file")
	}
	if docs := h.do(t, tenant, http.MethodGet, "/v1/documents", nil, "").Body.String(); !strings.Contains(docs, docID) {
		t.Fatal("a refused delete removed the document")
	}
}

// flakyStorage fails Delete while failing is set.
type flakyStorage struct {
	upload.Storage
	failing atomic.Bool
}

func (f *flakyStorage) Delete(ctx context.Context, uri string) error {
	if f.failing.Load() {
		return errors.New("object storage returned 503 for DELETE")
	}
	return f.Storage.Delete(ctx, uri)
}

// Storage down at delete time: the document is deleted anyway, the object is
// kept in the outbox, and the sweeper removes it once storage is back.
func TestDeleteDocumentRetriesTheStoredObject(t *testing.T) {
	var flaky *flakyStorage
	h := newHarness(t, 1<<20, func(d *RetrievalDeps) {
		flaky = &flakyStorage{Storage: d.Storage}
		d.Storage = flaky
	})
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "delete_retry")
	docID, uri, _ := readyDoc(t, h, tenant, "Retry me", "Text of a document whose bytes outlive one failed delete.")

	flaky.failing.Store(true)
	if rec := h.do(t, tenant, http.MethodDelete, "/v1/documents/"+docID, nil, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete with storage down: status %d", rec.Code)
	}
	if docs := h.do(t, tenant, http.MethodGet, "/v1/documents", nil, "").Body.String(); strings.Contains(docs, docID) {
		t.Fatal("a storage failure resurrected the document")
	}
	var id int64
	var attempts int
	if err := pool.QueryRow(ctx, `SELECT id, attempts FROM storage_deletions WHERE source_uri = $1`, uri).Scan(&id, &attempts); err != nil {
		t.Fatalf("no outbox row for the object: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts %d, want 1", attempts)
	}
	if _, err := os.Stat(uri); err != nil {
		t.Fatal("file should still be there while storage is down")
	}

	// Still down: the sweep takes the row, fails, backs off.
	_, _ = pool.Exec(ctx, `UPDATE storage_deletions SET not_before = now() - interval '1 second' WHERE id = $1`, id)
	h.s.sweepStorageDeletions(ctx)
	_ = pool.QueryRow(ctx, `SELECT attempts FROM storage_deletions WHERE id = $1`, id).Scan(&attempts)
	if attempts != 2 {
		t.Fatalf("attempts after a failed sweep %d, want 2", attempts)
	}

	// Back up: the next due sweep deletes the file and clears the row.
	flaky.failing.Store(false)
	_, _ = pool.Exec(ctx, `UPDATE storage_deletions SET not_before = now() - interval '1 second' WHERE id = $1`, id)
	h.s.sweepStorageDeletions(ctx)
	if _, err := os.Stat(uri); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("sweeper did not delete the file")
	}
	var left int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM storage_deletions WHERE id = $1`, id).Scan(&left)
	if left != 0 {
		t.Fatal("outbox row left after a successful delete")
	}
}

func TestUploadQuota(t *testing.T) {
	h := newHarness(t, 1<<20, func(d *RetrievalDeps) { d.Quota = store.Quota{MaxDocuments: 1, MaxBytes: 1 << 20} })
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "quota_http")

	upload := func(name string) *httptest.ResponseRecorder {
		body, ct := multipartFile(t, "file", name, []byte("# Notes\n\nSome text in "+name))
		return h.do(t, tenant, http.MethodPost, "/v1/documents", body, ct)
	}
	first := upload("one.md")
	if first.Code != http.StatusAccepted {
		t.Fatalf("first upload %d: %s", first.Code, first.Body)
	}
	second := upload("two.md")
	if second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "limit of 1 documents") {
		t.Fatalf("over quota: %d %s", second.Code, second.Body)
	}
	if entries, _ := os.ReadDir(h.dir + "/" + tenant); len(entries) != 1 {
		t.Fatalf("%d files stored, the refused upload must be cleaned up", len(entries))
	}
	var q store.Queued
	_ = json.Unmarshal(first.Body.Bytes(), &q)
	if rec := h.do(t, tenant, http.MethodDelete, "/v1/documents/"+q.DocumentID, nil, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete %d", rec.Code)
	}
	if rec := upload("three.md"); rec.Code != http.StatusAccepted {
		t.Fatalf("after a delete the quota has room again: %d %s", rec.Code, rec.Body)
	}
}

func TestUploadRateLimitPerUser(t *testing.T) {
	h := newHarness(t, 1<<20, func(d *RetrievalDeps) {
		d.UploadLimiter = ratelimit.NewMemory()
		d.UploadLimit = ratelimit.Limit{PerMinute: 2, Burst: 2, Period: time.Hour}
	})
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "rate_http")
	sent := 0
	send := func(subject string) *httptest.ResponseRecorder {
		sent++ // distinct bytes: the same file twice is a duplicate, not a second upload
		body, ct := multipartFile(t, "file", "n.md", []byte(fmt.Sprintf("# note %d", sent)))
		return h.doAs(t, h.tokenAs(t, tenant, subject, "user"), http.MethodPost, "/v1/documents", body, ct)
	}
	for i := range 2 {
		if rec := send("alice"); rec.Code != http.StatusAccepted {
			t.Fatalf("upload %d: %d %s", i+1, rec.Code, rec.Body)
		}
	}
	rec := send("alice")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("third upload in the hour: %d %s", rec.Code, rec.Body)
	}
	secs, _ := strconv.Atoi(rec.Header().Get("Retry-After"))
	if secs < 60 || !strings.Contains(rec.Body.String(), "this hour's 2 uploads") {
		t.Fatalf("Retry-After %q, body %s", rec.Header().Get("Retry-After"), rec.Body)
	}
	if rec := send("bob"); rec.Code != http.StatusAccepted {
		t.Fatalf("another user's allowance is separate: %d", rec.Code)
	}
}
