package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v3/jwa"
	"github.com/lestrrat-go/jwx/v3/jwk"
	"github.com/lestrrat-go/jwx/v3/jwt"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
	"github.com/samanx10/conduit/gateway/internal/ratelimit"
	"github.com/samanx10/conduit/gateway/internal/retrieval"
	"github.com/samanx10/conduit/gateway/internal/store"
	"github.com/samanx10/conduit/gateway/internal/testdb"
)

// tokenGroups mints a human token with a role and a groups claim.
func (h harness) tokenGroups(t *testing.T, tenant, subject, role string, groups ...string) string {
	t.Helper()
	if groups == nil {
		groups = []string{}
	}
	b := jwt.NewBuilder().Subject(subject).Issuer("iss").Audience([]string{"conduit-api"}).
		IssuedAt(time.Now()).Expiration(time.Now().Add(time.Minute)).
		Claim("role", role).Claim("tenant", tenant).Claim("groups", groups).Claim("name", "Pat "+subject)
	tok, _ := b.Build()
	key, _ := jwk.Import(h.priv)
	_ = key.Set(jwk.KeyIDKey, "k")
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.EdDSA(), key))
	if err != nil {
		t.Fatal(err)
	}
	return string(signed)
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %d %q: %v", rec.Code, rec.Body, err)
	}
	return out
}

// uploadForm builds a multipart body; fields come first, then the file,
// then trailing fields.
func uploadForm(t *testing.T, name string, content []byte, before, after map[string][]string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, vs := range before {
		for _, v := range vs {
			_ = w.WriteField(k, v)
		}
	}
	part, err := w.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(content)
	for k, vs := range after {
		for _, v := range vs {
			_ = w.WriteField(k, v)
		}
	}
	_ = w.Close()
	return &buf, w.FormDataContentType()
}

type listing struct {
	Documents  []store.Document `json:"documents"`
	NextCursor *string          `json:"next_cursor"`
	Total      int              `json:"total"`
	Counts     map[string]int   `json:"counts"`
	Usage      store.Usage      `json:"usage"`
	Uploads    *struct {
		PerHour   int `json:"per_hour"`
		Remaining int `json:"remaining"`
	} `json:"uploads"`
}

func list(t *testing.T, h harness, token, query string) listing {
	t.Helper()
	rec := h.doAs(t, token, http.MethodGet, "/v1/documents"+query, nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list %s: %d %s", query, rec.Code, rec.Body)
	}
	var l listing
	if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

// A 300-document tenant pages through everything newest first with the
// cursor, no row twice and none skipped, and can then delete its oldest.
func TestDocumentListPagesWithACursor(t *testing.T) {
	h := newHarness(t, 1<<20, func(d *RetrievalDeps) { d.Quota = store.Quota{MaxDocuments: 500, MaxBytes: 1 << 30} })
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "paging_http")
	// 300 documents with distinct, increasing timestamps, every 7th failed;
	// titles carry a literal % and _ so the search must not treat them as
	// wildcards.
	if _, err := pool.Exec(ctx, `
		INSERT INTO documents (tenant_id, title, source_uri, mime, status, size_bytes, created_at)
		SELECT $1, CASE WHEN g % 50 = 0 THEN 'Quarterly 100% plan_' || g ELSE 'Note ' || g END,
		       '/tmp/paging/' || $1 || '/' || g, 'text/markdown',
		       CASE WHEN g % 7 = 0 THEN 'failed' ELSE 'ready' END, 10,
		       now() - make_interval(secs => 1000 - g)
		FROM generate_series(1, 300) g`, tenant); err != nil {
		t.Fatal(err)
	}
	token := h.token(t, tenant)

	seen := map[string]bool{}
	var order []string
	cursor := ""
	pages := 0
	for {
		q := "?limit=40"
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		l := list(t, h, token, q)
		pages++
		if l.Total != 300 || l.Counts["failed"] != 42 || l.Counts["ready"] != 258 {
			t.Fatalf("totals %d %v", l.Total, l.Counts)
		}
		if l.Usage.Documents != 300 || l.Usage.Bytes != 3000 || l.Usage.MaxDocuments != 500 {
			t.Fatalf("usage %+v", l.Usage)
		}
		for _, d := range l.Documents {
			if seen[d.ID] {
				t.Fatalf("%s listed twice", d.ID)
			}
			seen[d.ID] = true
			order = append(order, d.Title)
		}
		if l.NextCursor == nil {
			break
		}
		cursor = *l.NextCursor
	}
	if len(seen) != 300 || pages != 8 {
		t.Fatalf("%d documents over %d pages, want 300 over 8", len(seen), pages)
	}
	if order[0] != "Quarterly 100% plan_300" || order[299] != "Note 1" {
		t.Fatalf("not newest first: %q ... %q", order[0], order[299])
	}

	failed := list(t, h, token, "?status=failed&limit=200")
	if len(failed.Documents) != 42 || failed.Total != 42 || failed.NextCursor != nil {
		t.Fatalf("failed filter: %d docs, total %d", len(failed.Documents), failed.Total)
	}
	for _, d := range failed.Documents {
		if d.Status != "failed" {
			t.Fatalf("status filter let %s through", d.Status)
		}
	}
	search := list(t, h, token, "?q="+url.QueryEscape("100% PLAN_"))
	if len(search.Documents) != 6 || search.Total != 6 || search.Counts["ready"]+search.Counts["failed"] != 6 {
		t.Fatalf("title search: %d docs, total %d", len(search.Documents), search.Total)
	}
	if l := list(t, h, token, "?q="+url.QueryEscape("%")); l.Total != 6 {
		t.Fatalf("a %% in the search is literal: total %d", l.Total)
	}

	for _, bad := range []string{"?status=archived", "?limit=0", "?limit=201", "?cursor=bm90LWEtY3Vyc29y", "?q=" + strings.Repeat("a", 201)} {
		if rec := h.do(t, tenant, http.MethodGet, "/v1/documents"+bad, nil, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d, want 400", bad, rec.Code)
		}
	}

	// The oldest is on the last page, and it can be deleted.
	oldest := list(t, h, token, "?q=Note+1&limit=200")
	var id string
	for _, d := range oldest.Documents {
		if d.Title == "Note 1" {
			id = d.ID
		}
	}
	if rec := h.do(t, tenant, http.MethodDelete, "/v1/documents/"+id, nil, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete oldest: %d %s", rec.Code, rec.Body)
	}
	if l := list(t, h, token, "?limit=1"); l.Total != 299 || l.Usage.Documents != 299 {
		t.Fatalf("after delete: total %d usage %d", l.Total, l.Usage.Documents)
	}
}

func TestUploadDuplicateReturnsTheFirstDocument(t *testing.T) {
	h := newHarness(t, 1<<20, func(d *RetrievalDeps) {
		d.UploadLimiter = ratelimit.NewMemory()
		d.UploadLimit = ratelimit.Limit{PerMinute: 10, Burst: 10, Period: time.Hour}
	})
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "dedupe_http")
	content := []byte("# Travel policy\n\nBook economy for flights under six hours.")

	if l := list(t, h, h.token(t, tenant), ""); l.Uploads == nil || l.Uploads.PerHour != 10 || l.Uploads.Remaining != 10 {
		t.Fatalf("allowance before any upload: %+v", l.Uploads)
	}
	body, ct := uploadForm(t, "Travel policy.md", content, nil, nil)
	first := h.do(t, tenant, http.MethodPost, "/v1/documents", body, ct)
	if first.Code != http.StatusAccepted {
		t.Fatalf("first upload %d %s", first.Code, first.Body)
	}
	firstBody := decode(t, first)
	if firstBody["duplicate"] != false || firstBody["uploads_remaining"] != float64(9) {
		t.Fatalf("first body %v", firstBody)
	}
	// Same bytes, another name: one document, and the answer names it.
	body, ct = uploadForm(t, "travel (copy).md", content, nil, nil)
	second := h.do(t, tenant, http.MethodPost, "/v1/documents", body, ct)
	if second.Code != http.StatusOK {
		t.Fatalf("duplicate upload %d %s", second.Code, second.Body)
	}
	dup := decode(t, second)
	of, _ := dup["duplicate_of"].(map[string]any)
	if dup["duplicate"] != true || of["id"] != firstBody["document_id"] || of["title"] != "Travel policy" ||
		!strings.Contains(dup["detail"].(string), "Already uploaded as Travel policy") {
		t.Fatalf("duplicate body %v", dup)
	}
	l := list(t, h, h.token(t, tenant), "")
	if l.Total != 1 || l.Uploads.Remaining != 8 {
		t.Fatalf("after a duplicate: %d documents, %d uploads left", l.Total, l.Uploads.Remaining)
	}
	entries, _ := os.ReadDir(h.dir + "/" + tenant)
	if len(entries) != 1 {
		t.Fatalf("%d files stored; the duplicate's copy must be removed", entries)
	}
	var sha *string
	_ = pool.QueryRow(context.Background(), `SELECT content_sha256 FROM documents WHERE id = $1`, firstBody["document_id"]).Scan(&sha)
	if sha == nil || len(*sha) != 64 {
		t.Fatalf("content hash not stored: %v", sha)
	}

	// Another tenant uploading the same bytes is not a duplicate.
	other := testdb.Tenant(t, pool, "dedupe_other")
	body, ct = uploadForm(t, "Travel policy.md", content, nil, nil)
	if rec := h.do(t, other, http.MethodPost, "/v1/documents", body, ct); rec.Code != http.StatusAccepted {
		t.Fatalf("other tenant: %d %s", rec.Code, rec.Body)
	}

	// A duplicate of a document the uploader can't see is refused without
	// naming it.
	if _, err := pool.Exec(context.Background(), `UPDATE documents SET acl = '{hr}' WHERE id = $1`, firstBody["document_id"]); err != nil {
		t.Fatal(err)
	}
	body, ct = uploadForm(t, "again.md", content, nil, nil)
	hidden := decode(t, h.doAs(t, h.tokenGroups(t, tenant, "user_2", "member"), http.MethodPost, "/v1/documents", body, ct))
	if hidden["duplicate"] != true || hidden["duplicate_of"] != nil || strings.Contains(fmt.Sprint(hidden), "Travel") {
		t.Fatalf("hidden duplicate leaks: %v", hidden)
	}
}

// "Visible to: hr" on upload: members and agents without hr never see the
// document or its passages; an hr member does.
func TestUploadVisibleToATeam(t *testing.T) {
	h := newHarness(t, 1<<20)
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "acl_upload_http")
	hrMember := h.tokenGroups(t, tenant, "user_hr", "member", "hr")
	member := h.tokenGroups(t, tenant, "user_it", "member", "it")

	// Groups before and after the file are both read, deduplicated, sorted.
	body, ct := uploadForm(t, "Bands.md", []byte("# Pay bands\n\nBand 4 is the zebra band."),
		map[string][]string{"groups": {"hr"}}, map[string][]string{"groups": {"payroll, hr"}})
	rec := h.doAs(t, h.tokenGroups(t, tenant, "user_hr", "member", "hr", "payroll"), http.MethodPost, "/v1/documents", body, ct)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	up := decode(t, rec)
	if fmt.Sprint(up["acl"]) != "[hr payroll]" {
		t.Fatalf("acl %v", up["acl"])
	}
	docID := up["document_id"].(string)
	// The worker copies the document's ACL onto its chunks; play that here.
	if _, err := pool.Exec(ctx, `
		INSERT INTO chunks (tenant_id, document_id, ord, text, acl, embedding)
		SELECT $1, id, 0, 'Band 4 is the zebra band.', acl, array_fill(0.01::real, ARRAY[768])::vector
		FROM documents WHERE id = $2`, tenant, docID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE documents SET status = 'ready' WHERE id = $1`, docID); err != nil {
		t.Fatal(err)
	}

	if l := list(t, h, member, ""); l.Total != 0 {
		t.Fatal("a member outside hr lists the document")
	}
	if rec := h.doAs(t, member, http.MethodGet, "/v1/documents/"+docID, nil, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("detail for a member outside hr: %d", rec.Code)
	}
	if l := list(t, h, hrMember, ""); l.Total != 1 {
		t.Fatal("an hr member does not list the document")
	}
	for _, scope := range []retrieval.Scope{{Tenant: tenant}, {Tenant: tenant, Groups: []string{"it"}}} {
		hits, err := h.s.repo.Search(ctx, scope, retrieval.Query{Text: "zebra band", Mode: retrieval.ModeKeyword})
		if err != nil || len(hits) != 0 {
			t.Fatalf("scope %v (an agent without hr) sees %d hits, %v", scope.Groups, len(hits), err)
		}
	}
	hits, err := h.s.repo.Search(ctx, retrieval.Scope{Tenant: tenant, Groups: []string{"hr"}}, retrieval.Query{Text: "zebra band", Mode: retrieval.ModeKeyword})
	if err != nil || len(hits) != 1 {
		t.Fatalf("hr scope: %d hits, %v", len(hits), err)
	}

	cases := []struct {
		name   string
		token  string
		groups []string
		want   int
	}{
		{"not a slug", hrMember, []string{"Human Resources"}, http.StatusBadRequest},
		{"a team the uploader is not in", member, []string{"hr"}, http.StatusBadRequest},
		{"too many teams", hrMember, []string{"a1,a2,a3,a4,a5,a6,a7,a8,a9,a10,a11,a12,a13,a14,a15,a16,a17,a18,a19,a20,hr"}, http.StatusBadRequest},
	}
	for i, tc := range cases {
		body, ct := uploadForm(t, "x.md", []byte(fmt.Sprintf("# x %d", i)), map[string][]string{"groups": tc.groups}, nil)
		if rec := h.doAs(t, tc.token, http.MethodPost, "/v1/documents", body, ct); rec.Code != tc.want {
			t.Fatalf("%s: %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	if l := list(t, h, hrMember, ""); l.Usage.Documents != 1 {
		t.Fatalf("a refused upload was stored: %d documents", l.Usage.Documents)
	}
}

// PATCH /acl changes the document and every chunk in one transaction with an
// admin event, and retrieval follows it at once.
func TestSetDocumentACL(t *testing.T) {
	h := newHarness(t, 1<<20)
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "acl_patch_http")
	docID, _, _ := readyDoc(t, h, tenant, "Incident playbook", "Quokka escalation goes to the duty manager.", "Quokka drills run monthly.")
	admin := h.tokenGroups(t, tenant, "user_admin", "admin", "security")
	member := h.tokenGroups(t, tenant, "user_m", "member")
	patch := func(token string, body string) *httptest.ResponseRecorder {
		return h.doAs(t, token, http.MethodPatch, "/v1/documents/"+docID+"/acl", strings.NewReader(body), "application/json")
	}
	visibleTo := func(groups ...string) int {
		hits, err := h.s.repo.Search(ctx, retrieval.Scope{Tenant: tenant, Groups: groups}, retrieval.Query{Text: "quokka", Mode: retrieval.ModeKeyword})
		if err != nil {
			t.Fatal(err)
		}
		return len(hits)
	}
	if visibleTo() != 2 {
		t.Fatal("unrestricted document not visible to everyone")
	}

	if rec := patch(member, `{"groups":["security"]}`); rec.Code != http.StatusForbidden {
		t.Fatalf("member patch: %d", rec.Code)
	}
	rec := patch(admin, `{"groups":["security","Security "]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad slug: %d %s", rec.Code, rec.Body)
	}
	rec = patch(admin, `{"groups":["hr"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "lose access") {
		t.Fatalf("self lockout: %d %s", rec.Code, rec.Body)
	}
	if rec := patch(admin, `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing groups: %d", rec.Code)
	}
	rec = patch(admin, `{"groups":["security"," security","ops"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", rec.Code, rec.Body)
	}
	if got := decode(t, rec)["acl"]; fmt.Sprint(got) != "[ops security]" {
		t.Fatalf("acl %v", got)
	}
	if visibleTo() != 0 || visibleTo("it") != 0 || visibleTo("ops") != 2 {
		t.Fatal("retrieval did not follow the new ACL")
	}
	var stale int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM chunks WHERE document_id = $1 AND acl <> '{ops,security}'`, docID).Scan(&stale)
	if stale != 0 {
		t.Fatalf("%d chunks kept the old ACL", stale)
	}
	// Same list again: no change, no second event.
	if rec := patch(admin, `{"groups":["ops","security"]}`); rec.Code != http.StatusOK {
		t.Fatalf("no-op patch: %d", rec.Code)
	}
	// The member, outside both teams, now gets a 404 like any unknown id.
	if rec := patch(h.tokenGroups(t, tenant, "user_a2", "admin"), `{"groups":[]}`); rec.Code != http.StatusNotFound {
		t.Fatalf("admin outside the teams: %d", rec.Code)
	}
	if rec := patch(admin, `{"groups":[]}`); rec.Code != http.StatusOK || visibleTo() != 2 {
		t.Fatalf("back to everyone: %d", rec.Code)
	}
	events, err := adminlog.Recent(ctx, pool, tenant, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ev := range events {
		if ev.Action == adminlog.DocumentACL && ev.TargetID == docID {
			got = append(got, fmt.Sprint(ev.Detail["to"]))
			if ev.Actor != "user_admin" || ev.ActorName != "Pat user_admin" || ev.Detail["title"] != nil {
				t.Fatalf("event %+v", ev)
			}
		}
	}
	if strings.Join(got, " ") != "[] [ops security]" {
		t.Fatalf("acl events %v", got)
	}
	other := testdb.Tenant(t, pool, "acl_patch_other")
	if rec := h.doAs(t, h.tokenGroups(t, other, "user_x", "admin"), http.MethodPatch, "/v1/documents/"+docID+"/acl",
		strings.NewReader(`{"groups":[]}`), "application/json"); rec.Code != http.StatusNotFound {
		t.Fatalf("another tenant: %d", rec.Code)
	}
}

func TestReingestQueuesAFreshJob(t *testing.T) {
	h := newHarness(t, 1<<20)
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "reingest_http")
	docID, _, _ := readyDoc(t, h, tenant, "Flaky scan", "Some text.")
	if _, err := pool.Exec(ctx, `UPDATE ingest_jobs SET status = 'failed', attempts = 3, last_error = 'retries exhausted' WHERE document_id = $1`, docID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE documents SET status = 'failed', error = 'retries exhausted' WHERE id = $1`, docID); err != nil {
		t.Fatal(err)
	}
	path := "/v1/documents/" + docID + "/reingest"
	if rec := h.doAs(t, h.tokenAs(t, tenant, "anon", "demo"), http.MethodPost, path, nil, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("demo: %d", rec.Code)
	}
	rec := h.doAs(t, h.tokenGroups(t, tenant, "user_m", "member"), http.MethodPost, path, nil, "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("reingest: %d %s", rec.Code, rec.Body)
	}
	var kind, status, by string
	var attempts int
	if err := pool.QueryRow(ctx, `
		SELECT kind, status, attempts, requested_by FROM ingest_jobs WHERE document_id = $1 ORDER BY id DESC LIMIT 1`,
		docID).Scan(&kind, &status, &attempts, &by); err != nil {
		t.Fatal(err)
	}
	if kind != "reingest" || status != "queued" || attempts != 0 || by != "user_m" {
		t.Fatalf("new job %s %s %d %s", kind, status, attempts, by)
	}
	detail := decode(t, h.do(t, tenant, http.MethodGet, "/v1/documents/"+docID, nil, ""))
	jobs := detail["jobs"].([]any)
	if detail["status"] != "pending" || detail["error"] != nil || len(jobs) != 2 ||
		jobs[0].(map[string]any)["kind"] != "reingest" || jobs[1].(map[string]any)["status"] != "failed" {
		t.Fatalf("detail after reingest: %v", detail)
	}
	if rec := h.do(t, tenant, http.MethodPost, path, nil, ""); rec.Code != http.StatusConflict {
		t.Fatalf("second reingest while queued: %d", rec.Code)
	}
	other := testdb.Tenant(t, pool, "reingest_other")
	for _, p := range []string{path, "/v1/documents/00000000-0000-0000-0000-000000000000/reingest", "/v1/documents/nope/reingest"} {
		tok := h.token(t, other)
		if p != path {
			tok = h.token(t, tenant)
		}
		if rec := h.doAs(t, tok, http.MethodPost, p, nil, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
}

func TestDocumentDetailAndPassages(t *testing.T) {
	h := newHarness(t, 1<<20)
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "detail_http")
	texts := make([]string, 7)
	for i := range texts {
		texts[i] = fmt.Sprintf("Passage number %d of the handbook.", i)
	}
	docID, _, chunkIDs := readyDoc(t, h, tenant, "Handbook", texts...)
	detail := decode(t, h.do(t, tenant, http.MethodGet, "/v1/documents/"+docID, nil, ""))
	if detail["title"] != "Handbook" || detail["chunks"] != float64(7) || len(detail["jobs"].([]any)) != 1 || detail["sample"] != false {
		t.Fatalf("detail %v", detail)
	}

	var got []string
	after := ""
	for range 10 {
		q := "?limit=3"
		if after != "" {
			q += "&after=" + after
		}
		body := decode(t, h.do(t, tenant, http.MethodGet, "/v1/documents/"+docID+"/passages"+q, nil, ""))
		for _, p := range body["passages"].([]any) {
			got = append(got, p.(map[string]any)["chunk_id"].(string))
		}
		next, ok := body["next_cursor"].(string)
		if !ok {
			break
		}
		after = next
	}
	if len(got) != 7 || got[0] != retrieval.ChunkID(chunkIDs[0]) || got[6] != retrieval.ChunkID(chunkIDs[6]) {
		t.Fatalf("passages %v", got)
	}
	if rec := h.do(t, tenant, http.MethodGet, "/v1/documents/"+docID+"/passages?after=7", nil, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad after: %d", rec.Code)
	}
	other := testdb.Tenant(t, pool, "detail_other")
	for _, p := range []string{"/v1/documents/" + docID, "/v1/documents/" + docID + "/passages"} {
		a := h.do(t, other, http.MethodGet, p, nil, "")
		b := h.do(t, other, http.MethodGet, strings.Replace(p, docID, "00000000-0000-0000-0000-000000000000", 1), nil, "")
		if a.Code != http.StatusNotFound || a.Body.String() != b.Body.String() {
			t.Fatalf("%s from another tenant: %d %q vs %q", p, a.Code, a.Body, b.Body)
		}
	}
}

func TestDeletionTrace(t *testing.T) {
	h := newHarness(t, 1<<20)
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "trace_http")
	hr := h.tokenGroups(t, tenant, "user_hr", "admin", "hr")
	for i := range 5 {
		id, _, _ := readyDoc(t, h, tenant, fmt.Sprintf("Old memo %d", i), "text")
		if i == 4 {
			if _, err := pool.Exec(ctx, `UPDATE documents SET acl = '{hr}' WHERE id = $1`, id); err != nil {
				t.Fatal(err)
			}
		}
		if rec := h.doAs(t, hr, http.MethodDelete, "/v1/documents/"+id, nil, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("delete %d: %d", i, rec.Code)
		}
	}
	page := func(token, q string) store.DeletionPage {
		rec := h.doAs(t, token, http.MethodGet, "/v1/documents/deletions"+q, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("deletions %s: %d %s", q, rec.Code, rec.Body)
		}
		var p store.DeletionPage
		_ = json.Unmarshal(rec.Body.Bytes(), &p)
		return p
	}
	first := page(hr, "?limit=3")
	if len(first.Deletions) != 3 || first.NextCursor == nil || first.Deletions[0].Title != "Old memo 4" ||
		first.Deletions[0].ActorName != "Pat user_hr" || first.Deletions[0].Actor != "user_hr" {
		t.Fatalf("first page %+v", first)
	}
	rest := page(hr, fmt.Sprintf("?limit=3&before=%d", *first.NextCursor))
	if len(rest.Deletions) != 2 || rest.NextCursor != nil || rest.Deletions[1].Title != "Old memo 0" {
		t.Fatalf("second page %+v", rest)
	}
	// The restricted document's title is as private as the document was.
	outside := page(h.tokenGroups(t, tenant, "user_m", "member"), "")
	if len(outside.Deletions) != 4 || strings.Contains(fmt.Sprint(outside), "memo 4") {
		t.Fatalf("member outside hr sees %+v", outside.Deletions)
	}
	if p := page(h.token(t, testdb.Tenant(t, pool, "trace_other")), ""); len(p.Deletions) != 0 {
		t.Fatal("another tenant reads the trace")
	}
	if rec := h.do(t, tenant, http.MethodGet, "/v1/documents/deletions?before=x", nil, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad cursor: %d", rec.Code)
	}
}

func TestSampleLoadIsIdempotentPerTenant(t *testing.T) {
	h := newHarness(t, 1<<20)
	pool := testdb.Open(t)
	ctx := context.Background()
	tenant := testdb.Tenant(t, pool, "sample_http")
	other := testdb.Tenant(t, pool, "sample_other")
	member := h.tokenGroups(t, tenant, "user_m", "member", "hr")

	status := decode(t, h.doAs(t, member, http.MethodGet, "/v1/workspace/sample", nil, ""))
	if status["status"] != "none" {
		t.Fatalf("before: %v", status)
	}
	if rec := h.doAs(t, h.tokenAs(t, tenant, "anon", "demo"), http.MethodPost, "/v1/workspace/sample", nil, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("demo: %d", rec.Code)
	}
	first := h.doAs(t, member, http.MethodPost, "/v1/workspace/sample", nil, "")
	if first.Code != http.StatusAccepted {
		t.Fatalf("first: %d %s", first.Code, first.Body)
	}
	firstBody := decode(t, first)
	second := h.doAs(t, member, http.MethodPost, "/v1/workspace/sample", strings.NewReader(`{"teams":["it"]}`), "application/json")
	if second.Code != http.StatusOK || decode(t, second)["job_id"] != firstBody["job_id"] {
		t.Fatalf("second: %d %s", second.Code, second.Body)
	}
	var n int
	var params map[string]any
	_ = pool.QueryRow(ctx, `SELECT count(*), max(params::text)::jsonb FROM ingest_jobs WHERE tenant_id = $1 AND kind = 'sample_load'`, tenant).Scan(&n, &params)
	if n != 1 || fmt.Sprint(params["teams"]) != "[hr]" {
		t.Fatalf("%d sample jobs, params %v (the caller's groups stand in for the teams)", n, params)
	}
	if s := decode(t, h.do(t, other, http.MethodGet, "/v1/workspace/sample", nil, "")); s["status"] != "none" {
		t.Fatalf("another tenant sees the load: %v", s)
	}

	// The worker's side, played here: it queued two documents, one ready.
	if _, err := pool.Exec(ctx, `
		INSERT INTO documents (tenant_id, title, source_uri, mime, status)
		VALUES ($1, 'Billing policy', 'sample://acme/billing-policy.md', 'text/markdown', 'ready'),
		       ($1, 'Expense policy', 'sample://acme/expense-policy.md', 'text/markdown', 'pending')`, tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ingest_jobs SET status = 'done', result = '{"documents": 2}' WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	s := decode(t, h.doAs(t, member, http.MethodGet, "/v1/workspace/sample", nil, ""))
	docs := s["documents"].(map[string]any)
	if s["status"] != "done" || s["expected"] != float64(2) || docs["ready"] != float64(1) || docs["pending"] != float64(1) {
		t.Fatalf("progress %v", s)
	}
	if l := list(t, h, member, ""); len(l.Documents) != 2 || !l.Documents[0].Sample {
		t.Fatalf("sample documents not marked: %+v", l.Documents)
	}

	// A failed load can be asked for again; it is a new job.
	if _, err := pool.Exec(ctx, `UPDATE ingest_jobs SET status = 'failed', last_error = 'corpus missing' WHERE tenant_id = $1`, tenant); err != nil {
		t.Fatal(err)
	}
	if s := decode(t, h.doAs(t, member, http.MethodGet, "/v1/workspace/sample", nil, "")); s["status"] != "failed" || s["error"] != "corpus missing" {
		t.Fatalf("failed status %v", s)
	}
	again := h.doAs(t, member, http.MethodPost, "/v1/workspace/sample", strings.NewReader(`{"teams":["hr","security"]}`), "application/json")
	if again.Code != http.StatusAccepted || decode(t, again)["job_id"] == firstBody["job_id"] {
		t.Fatalf("after failure: %d %s", again.Code, again.Body)
	}
	if rec := h.doAs(t, member, http.MethodPost, "/v1/workspace/sample", strings.NewReader(`{"teams":["Not A Slug"]}`), "application/json"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad teams: %d", rec.Code)
	}
}

// The key test makes one real request through the provider client (here an
// httptest server) and reports ok, latency or the provider's status.
func TestModelKeyTest(t *testing.T) {
	var status atomic.Int32
	status.Store(200)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "sk-test-key-1234" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if code := int(status.Load()); code != 200 {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid x-api-key sk-test-key-1234"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ready [1]"}]}`))
	}))
	t.Cleanup(provider.Close)
	h := newHarness(t, 1<<20, func(d *RetrievalDeps) {
		d.Keys.AllowHTTP = true
		d.Keys.AnthropicBaseURL = provider.URL
	})
	pool := testdb.Open(t)
	tenant := testdb.Tenant(t, pool, "keytest_http")

	if rec := h.do(t, tenant, http.MethodPost, "/v1/settings/model-key/test", nil, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("no key: %d %s", rec.Code, rec.Body)
	}
	put := h.do(t, tenant, http.MethodPut, "/v1/settings/model-key",
		strings.NewReader(`{"provider":"anthropic","api_key":"sk-test-key-1234"}`), "application/json")
	if put.Code != http.StatusOK {
		t.Fatalf("put: %d %s", put.Code, put.Body)
	}
	ok := decode(t, h.do(t, tenant, http.MethodPost, "/v1/settings/model-key/test", nil, ""))
	if ok["ok"] != true || ok["provider"] != "anthropic" || ok["latency_ms"] == nil || ok["error"] != nil {
		t.Fatalf("ok test %v", ok)
	}
	status.Store(401)
	bad := h.do(t, tenant, http.MethodPost, "/v1/settings/model-key/test", nil, "")
	body := decode(t, bad)
	if bad.Code != http.StatusOK || body["ok"] != false || body["error"] != "provider returned 401" ||
		strings.Contains(bad.Body.String(), "sk-test") {
		t.Fatalf("failed test %d %v", bad.Code, body)
	}
	if rec := h.doAs(t, h.tokenGroups(t, tenant, "user_m", "member"), http.MethodPost, "/v1/settings/model-key/test", nil, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("member: %d", rec.Code)
	}
	if calls.Load() != 2 {
		t.Fatalf("%d provider calls, want 2", calls.Load())
	}
}
