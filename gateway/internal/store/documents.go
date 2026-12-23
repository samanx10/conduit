package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/samanx10/conduit/gateway/internal/adminlog"
)

// Document is the admin view of one ingested file.
type Document struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Status    string   `json:"status"`
	Mime      string   `json:"mime"`
	SizeBytes int64    `json:"size_bytes"`
	ACL       []string `json:"acl"`
	// Sample is true for a document the sample corpus load created.
	Sample    bool           `json:"sample"`
	CreatedBy *string        `json:"created_by"`
	PageCount *int           `json:"page_count"`
	Chunks    int            `json:"chunks"`
	Quality   map[string]any `json:"quality"`
	Error     *string        `json:"error"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	// The latest ingest job: queued, running, done or failed, with the
	// worker's reason when it failed.
	JobStatus *string `json:"job_status"`
	JobError  *string `json:"job_error"`
	JobKind   *string `json:"job_kind"`
}

// DocumentStatuses are the values of documents.status, in pipeline order.
var DocumentStatuses = []string{"pending", "ingesting", "ready", "failed"}

// SampleURIPrefix marks a document the sample corpus load created: the worker
// resolves sample://<corpus>/<file> against the corpus bundled with it.
const SampleURIPrefix = "sample://"

// DocumentQuery filters and pages the listing. The zero value is the newest
// page of everything the caller can see.
type DocumentQuery struct {
	// Status is one of DocumentStatuses, or empty for all.
	Status string
	// Title matches documents whose title contains it, ignoring case.
	Title string
	// Cursor is the NextCursor of the previous page.
	Cursor string
	Limit  int
}

// DocumentPage is one page of the listing.
type DocumentPage struct {
	Documents []Document `json:"documents"`
	// NextCursor fetches the next (older) page; null on the last one.
	NextCursor *string `json:"next_cursor"`
	// Total is how many documents match the filters, over all pages.
	Total int `json:"total"`
	// Counts are the caller's documents per status that match the title
	// filter (not the status filter), for the status chips.
	Counts map[string]int `json:"counts"`
}

// ErrBadQuery is a listing filter or cursor the caller got wrong.
type ErrBadQuery struct{ Reason string }

func (e ErrBadQuery) Error() string { return e.Reason }

// MaxTitleQuery caps the title filter.
const MaxTitleQuery = 200

// DefaultPageSize and MaxPageSize bound a listing page.
const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// documentColumns is what every document read selects, in Document's scan
// order. $1 is always the tenant and $2 the caller's groups.
const documentColumns = `
	d.id, d.title, d.status, d.mime, d.size_bytes, d.acl,
	starts_with(d.source_uri, 'sample://') AS sample, d.created_by,
	d.page_count, d.quality, d.error, d.created_at, d.updated_at,
	(SELECT count(*) FROM chunks c WHERE c.document_id = d.id)::int AS chunks,
	j.status, j.last_error, j.kind
	FROM documents d
	LEFT JOIN LATERAL (
		SELECT status, last_error, kind FROM ingest_jobs
		WHERE document_id = d.id ORDER BY id DESC LIMIT 1
	) j ON true`

// visibleDocuments is the tenant + ACL rule for documents, the same one the
// chunks follow: an empty ACL means everyone in the tenant, otherwise the
// caller's groups must intersect it.
const visibleDocuments = `d.tenant_id = $1 AND (cardinality(d.acl) = 0 OR d.acl && $2::text[])`

func scanDocument(row pgx.Row) (Document, error) {
	var d Document
	err := row.Scan(&d.ID, &d.Title, &d.Status, &d.Mime, &d.SizeBytes, &d.ACL, &d.Sample, &d.CreatedBy,
		&d.PageCount, &d.Quality, &d.Error, &d.CreatedAt, &d.UpdatedAt, &d.Chunks,
		&d.JobStatus, &d.JobError, &d.JobKind)
	if d.ACL == nil {
		d.ACL = []string{}
	}
	return d, err
}

// Documents lists one page of the tenant's documents that the caller's groups
// may read, newest first. Tenant and groups come from a verified token; there
// is no parameter that lets a caller ask for another tenant.
//
// Paging is a keyset on (created_at, id), so deep pages cost what the first
// one does and a document uploaded while someone pages never shifts a page.
func (s *Store) Documents(ctx context.Context, tenant string, groups []string, q DocumentQuery) (DocumentPage, error) {
	if tenant == "" {
		return DocumentPage{}, fmt.Errorf("documents: no tenant")
	}
	if q.Limit <= 0 {
		q.Limit = DefaultPageSize
	}
	if q.Limit > MaxPageSize {
		return DocumentPage{}, ErrBadQuery{fmt.Sprintf("limit is at most %d", MaxPageSize)}
	}
	if q.Status != "" && !slices.Contains(DocumentStatuses, q.Status) {
		return DocumentPage{}, ErrBadQuery{"status must be one of " + strings.Join(DocumentStatuses, ", ")}
	}
	q.Title = strings.TrimSpace(q.Title)
	if len(q.Title) > MaxTitleQuery {
		return DocumentPage{}, ErrBadQuery{fmt.Sprintf("the title filter is limited to %d characters", MaxTitleQuery)}
	}
	var after *time.Time
	var afterID *string
	if q.Cursor != "" {
		at, id, err := decodeCursor(q.Cursor)
		if err != nil {
			return DocumentPage{}, ErrBadQuery{"cursor is not one this API returned"}
		}
		after, afterID = &at, &id
	}
	if groups == nil {
		groups = []string{}
	}
	pattern := likePattern(q.Title)

	rows, err := s.pool.Query(ctx, `
		SELECT `+documentColumns+`
		WHERE `+visibleDocuments+`
		  AND ($3 = '' OR d.status = $3)
		  AND d.title ILIKE $4
		  AND ($5::timestamptz IS NULL OR (d.created_at, d.id) < ($5, $6::uuid))
		ORDER BY d.created_at DESC, d.id DESC
		LIMIT $7`, tenant, groups, q.Status, pattern, after, afterID, q.Limit+1)
	if err != nil {
		return DocumentPage{}, fmt.Errorf("documents: %w", err)
	}
	docs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Document, error) { return scanDocument(row) })
	if err != nil {
		return DocumentPage{}, fmt.Errorf("documents scan: %w", err)
	}
	page := DocumentPage{Documents: docs, Counts: map[string]int{}}
	if len(docs) > q.Limit {
		page.Documents = docs[:q.Limit]
		last := page.Documents[q.Limit-1]
		next := encodeCursor(last.CreatedAt, last.ID)
		page.NextCursor = &next
	}

	for _, st := range DocumentStatuses {
		page.Counts[st] = 0
	}
	crow, err := s.pool.Query(ctx, `
		SELECT d.status, count(*)::int FROM documents d
		WHERE `+visibleDocuments+` AND d.title ILIKE $3
		GROUP BY d.status`, tenant, groups, pattern)
	if err != nil {
		return DocumentPage{}, fmt.Errorf("document counts: %w", err)
	}
	defer crow.Close()
	all := 0
	for crow.Next() {
		var st string
		var n int
		if err := crow.Scan(&st, &n); err != nil {
			return DocumentPage{}, fmt.Errorf("document counts scan: %w", err)
		}
		page.Counts[st] = n
		all += n
	}
	if err := crow.Err(); err != nil {
		return DocumentPage{}, err
	}
	page.Total = all
	if q.Status != "" {
		page.Total = page.Counts[q.Status]
	}
	return page, nil
}

// likePattern is an ILIKE pattern matching titles that contain v literally.
func likePattern(v string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(v) + "%"
}

// A cursor is the last row's (created_at, id), opaque to the client.
// Postgres keeps microseconds, so UnixMicro round-trips exactly.
func encodeCursor(at time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(at.UnixMicro(), 10) + "." + id))
}

func decodeCursor(c string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, "", err
	}
	micros, id, ok := strings.Cut(string(raw), ".")
	if !ok || !uuidPattern.MatchString(id) {
		return time.Time{}, "", errors.New("malformed cursor")
	}
	n, err := strconv.ParseInt(micros, 10, 64)
	if err != nil {
		return time.Time{}, "", err
	}
	return time.UnixMicro(n), id, nil
}

// Usage is what a tenant stores against its quota. It counts every document
// in the tenant, the ones the caller can't see included: the quota does.
type Usage struct {
	Documents    int   `json:"documents"`
	Bytes        int64 `json:"bytes"`
	MaxDocuments int   `json:"max_documents"`
	MaxBytes     int64 `json:"max_bytes"`
}

// Usage sums the tenant's documents the way the upload quota check does.
func (s *Store) Usage(ctx context.Context, tenant string, quota Quota) (Usage, error) {
	u := Usage{MaxDocuments: quota.MaxDocuments, MaxBytes: quota.MaxBytes}
	err := s.pool.QueryRow(ctx,
		`SELECT count(*)::int, coalesce(sum(size_bytes), 0)::bigint FROM documents WHERE tenant_id = $1`,
		tenant).Scan(&u.Documents, &u.Bytes)
	if err != nil {
		return Usage{}, fmt.Errorf("usage: %w", err)
	}
	return u, nil
}

// Job is one ingest job in a document's history.
type Job struct {
	ID          int64     `json:"id"`
	Kind        string    `json:"kind"`
	Status      string    `json:"status"`
	Attempts    int       `json:"attempts"`
	LastError   *string   `json:"last_error"`
	RequestedBy *string   `json:"requested_by"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// DocumentDetail is one document with its ingest history.
type DocumentDetail struct {
	Document
	ContentSHA256 *string `json:"content_sha256"`
	Jobs          []Job   `json:"jobs"`
}

// maxJobHistory caps the jobs a detail read returns, newest first.
const maxJobHistory = 20

// Document reads one document the caller can see. ErrNotFound covers another
// tenant's id, a group-restricted one and an id that never existed alike.
func (s *Store) Document(ctx context.Context, tenant string, groups []string, id string) (DocumentDetail, error) {
	if tenant == "" {
		return DocumentDetail{}, fmt.Errorf("document: no tenant")
	}
	if !uuidPattern.MatchString(id) {
		return DocumentDetail{}, ErrNotFound
	}
	if groups == nil {
		groups = []string{}
	}
	var out DocumentDetail
	row := s.pool.QueryRow(ctx, `
		SELECT `+documentColumns+`
		WHERE `+visibleDocuments+` AND d.id = $3`, tenant, groups, id)
	doc, err := scanDocument(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return DocumentDetail{}, ErrNotFound
	}
	if err != nil {
		return DocumentDetail{}, fmt.Errorf("document: %w", err)
	}
	out.Document = doc
	if err := s.pool.QueryRow(ctx, `SELECT content_sha256 FROM documents WHERE id = $1`, id).Scan(&out.ContentSHA256); err != nil {
		return DocumentDetail{}, fmt.Errorf("document hash: %w", err)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, kind, status, attempts, last_error, requested_by, created_at, updated_at
		FROM ingest_jobs WHERE document_id = $1
		ORDER BY id DESC LIMIT $2`, id, maxJobHistory)
	if err != nil {
		return DocumentDetail{}, fmt.Errorf("document jobs: %w", err)
	}
	out.Jobs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Job, error) {
		var j Job
		return j, row.Scan(&j.ID, &j.Kind, &j.Status, &j.Attempts, &j.LastError, &j.RequestedBy, &j.CreatedAt, &j.UpdatedAt)
	})
	if err != nil {
		return DocumentDetail{}, fmt.Errorf("document jobs scan: %w", err)
	}
	return out, nil
}

// ErrJobOpen means the document already has a queued or running job.
var ErrJobOpen = errors.New("the document is already queued for ingestion")

// Reingest queues a fresh ingest job for one document the caller can see: a
// new row, so its attempts start at zero and the failed job stays in the
// history. The document goes back to pending, and search (which reads only
// ready documents) leaves it out until the worker has replaced its chunks.
//
// Locks are taken in the worker's order (the jobs, then the document), like
// a delete, so a re-ingest and an ingest in flight wait instead of deadlock.
func (s *Store) Reingest(ctx context.Context, tenant string, groups []string, id string, by adminlog.Actor) (Queued, error) {
	if tenant == "" {
		return Queued{}, fmt.Errorf("reingest: no tenant")
	}
	if !uuidPattern.MatchString(id) {
		return Queued{}, ErrNotFound
	}
	if groups == nil {
		groups = []string{}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Queued{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	q := Queued{DocumentID: id, Status: "pending", JobStatus: "queued"}
	if err := tx.QueryRow(ctx, `
		SELECT d.title FROM documents d
		WHERE `+visibleDocuments+` AND d.id = $3`, tenant, groups, id).Scan(&q.Title); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Queued{}, ErrNotFound
		}
		return Queued{}, fmt.Errorf("reingest: %w", err)
	}
	var open bool
	if err := tx.QueryRow(ctx, `
		SELECT coalesce(bool_or(status IN ('queued', 'running')), false)
		FROM (SELECT status FROM ingest_jobs WHERE document_id = $1 FOR UPDATE) j`, id).Scan(&open); err != nil {
		return Queued{}, fmt.Errorf("reingest lock jobs: %w", err)
	}
	if open {
		return Queued{}, ErrJobOpen
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO ingest_jobs (document_id, kind, requested_by)
		VALUES ($1, 'reingest', $2) RETURNING id`, id, nullIfEmpty(by.ID)).Scan(&q.JobID)
	if isUniqueViolation(err) {
		// Another request queued it between the check and the insert.
		return Queued{}, ErrJobOpen
	}
	if err != nil {
		return Queued{}, fmt.Errorf("reingest job: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE documents SET status = 'pending', error = NULL, updated_at = now()
		WHERE id = $1`, id); err != nil {
		return Queued{}, fmt.Errorf("reingest document: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Queued{}, err
	}
	return q, nil
}

// MaxACLGroups caps a document's allow-list, like the groups claim.
const MaxACLGroups = 20

var groupSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// CleanACL validates a document allow-list: team slugs (lowercase letters,
// digits, - and _, at most 63 characters), at most MaxACLGroups, deduplicated
// and sorted. An empty list means everyone in the workspace.
func CleanACL(groups []string) ([]string, error) {
	out, err := cleanSlugs(groups)
	if err != nil {
		return nil, err
	}
	if len(out) > MaxACLGroups {
		return nil, ErrBadQuery{fmt.Sprintf("a document can be limited to at most %d teams", MaxACLGroups)}
	}
	return out, nil
}

// MaxWorkspaceTeams bounds the team list a sample load is given: every team
// the workspace has, so more than one document's ACL may name.
const MaxWorkspaceTeams = 200

// CleanTeams checks a workspace's team slugs (the sample load's list), the
// same way as CleanACL but up to MaxWorkspaceTeams of them.
func CleanTeams(teams []string) ([]string, error) {
	out, err := cleanSlugs(teams)
	if err != nil {
		return nil, err
	}
	if len(out) > MaxWorkspaceTeams {
		return nil, ErrBadQuery{fmt.Sprintf("at most %d teams", MaxWorkspaceTeams)}
	}
	return out, nil
}

func cleanSlugs(groups []string) ([]string, error) {
	out := make([]string, 0, len(groups))
	for _, g := range groups {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if !groupSlug.MatchString(g) {
			return nil, ErrBadQuery{fmt.Sprintf("%q is not a team slug (lowercase letters, digits, - and _)", clipText(g, 40))}
		}
		if !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	slices.Sort(out)
	return out, nil
}

// ErrSelfLockout means an ACL would hide the document from the person
// setting it: none of the listed teams is one of theirs.
var ErrSelfLockout = errors.New("you would lose access: include a team you are in, or leave it visible to everyone")

// CheckReachable refuses an allow-list the caller would not be in. Nobody can
// hide a document from themselves, so nobody can strand one nobody can open.
func CheckReachable(acl, callerGroups []string) error {
	if len(acl) == 0 {
		return nil
	}
	for _, g := range acl {
		if slices.Contains(callerGroups, g) {
			return nil
		}
	}
	return ErrSelfLockout
}

// SetDocumentACL replaces one visible document's allow-list, on the document
// and every one of its chunks, in one transaction that also writes the
// document.acl admin event. Retrieval reads chunks.acl, so search, answers
// and get_passage follow the new list the moment this commits.
//
// The document's jobs are locked first, as a delete does: an ingest in flight
// holds its job's row until it commits its chunks, so this waits for it and
// then rewrites those chunks too, instead of missing chunks the worker is
// about to commit with the old list.
func (s *Store) SetDocumentACL(ctx context.Context, tenant string, groups []string, id string, acl []string, by adminlog.Actor) (Document, error) {
	if tenant == "" {
		return Document{}, fmt.Errorf("set acl: no tenant")
	}
	if !uuidPattern.MatchString(id) {
		return Document{}, ErrNotFound
	}
	acl, err := CleanACL(acl)
	if err != nil {
		return Document{}, err
	}
	if groups == nil {
		groups = []string{}
	}
	if err := CheckReachable(acl, groups); err != nil {
		return Document{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Document{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit

	var visible bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM documents d WHERE `+visibleDocuments+` AND d.id = $3)`,
		tenant, groups, id).Scan(&visible); err != nil {
		return Document{}, fmt.Errorf("set acl: %w", err)
	}
	if !visible {
		return Document{}, ErrNotFound
	}
	if _, err := tx.Exec(ctx, `SELECT id FROM ingest_jobs WHERE document_id = $1 FOR UPDATE`, id); err != nil {
		return Document{}, fmt.Errorf("set acl lock jobs: %w", err)
	}
	var old []string
	err = tx.QueryRow(ctx, `SELECT acl FROM documents WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, id, tenant).Scan(&old)
	if errors.Is(err, pgx.ErrNoRows) {
		return Document{}, ErrNotFound // deleted since the check
	}
	if err != nil {
		return Document{}, fmt.Errorf("set acl lock document: %w", err)
	}
	slices.Sort(old)
	if !slices.Equal(old, acl) {
		if _, err := tx.Exec(ctx, `UPDATE documents SET acl = $2, updated_at = now() WHERE id = $1`, id, acl); err != nil {
			return Document{}, fmt.Errorf("set acl document: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE chunks SET acl = $2 WHERE document_id = $1`, id, acl); err != nil {
			return Document{}, fmt.Errorf("set acl chunks: %w", err)
		}
		if old == nil {
			old = []string{}
		}
		// No title, as for document.delete: the change log is open to
		// people outside the document's groups.
		if err := adminlog.Record(ctx, tx, by.For(tenant, adminlog.DocumentACL, adminlog.TargetDocument, id,
			map[string]any{"from": old, "to": acl})); err != nil {
			return Document{}, err
		}
	}
	doc, err := scanDocument(tx.QueryRow(ctx, `SELECT `+documentColumns+` WHERE `+visibleDocuments+` AND d.id = $3`,
		tenant, acl, id))
	if err != nil {
		return Document{}, fmt.Errorf("set acl read back: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Document{}, err
	}
	return doc, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func nullIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
