"""Load the bundled sample corpus into one workspace (assumption A9, CUX-01).

`POST /v1/workspace/sample` queues one `sample_load` job for the tenant. The
worker, which ships with the corpus (ingest/corpus), expands it here into
ordinary rows: one document per file and one ingest job per document, so the
sample is extracted, chunked and embedded by exactly the path an upload takes,
and the documents are the workspace's own (they can be deleted, re-ingested
and restricted like any other).

Documents point at `sample://<corpus>/<file>`, which storage.local_copy
resolves against the corpus directory, so the rows don't depend on where the
worker happens to be installed.

The corpus's acl.json restricts some files to teams ("hr", "security"). A
workspace keeps a restriction only for the teams it has (job params `teams`);
otherwise the file is readable by everyone in it, which is what a workspace
with no teams would expect of a sample.

Idempotent: documents that are already there (same sample URI, or the same
bytes uploaded by someone) are skipped, so a retried load never duplicates.
The same transaction gives the workspace the sample directory (the people and
mock accounts the helpdesk tools look up), through seed_sample_directory,
which does nothing for a workspace that already has one.
"""

from __future__ import annotations

import hashlib
import os
from dataclasses import dataclass
from pathlib import Path

import psycopg

from ingest.extract import TEXT_SUFFIXES, ExtractionError, mime_for
from ingest.seed import acl_map, title_for

SAMPLE_CORPUS = "acme"
SAMPLE_SCHEME = "sample://"


class SampleUnavailable(ExtractionError):
    """The corpus isn't installed with this worker. Permanent for this job."""


def corpus_root() -> Path:
    """ingest/corpus, or INGEST_CORPUS_DIR for an image that keeps it elsewhere."""
    override = os.environ.get("INGEST_CORPUS_DIR", "").strip()
    if override:
        return Path(override).resolve()
    return (Path(__file__).resolve().parent.parent / "corpus").resolve()


def sample_uri(corpus: str, name: str) -> str:
    return f"{SAMPLE_SCHEME}{corpus}/{name}"


def resolve(uri: str) -> Path:
    """The file behind a sample:// URI, refusing anything outside the corpus."""
    rest = uri.removeprefix(SAMPLE_SCHEME)
    corpus, _, name = rest.partition("/")
    root = corpus_root()
    if not corpus or not name or "/" in name or name.startswith("."):
        raise ExtractionError(f"not a sample document uri: {uri!r}")
    path = (root / corpus / name).resolve()
    if path.parent != (root / corpus).resolve() or not path.is_file():
        raise SampleUnavailable(f"sample file {corpus}/{name} is not installed with this worker")
    return path


def sample_files(directory: Path) -> list[Path]:
    return sorted(
        p
        for p in directory.iterdir()
        if p.is_file() and p.suffix.lower() in TEXT_SUFFIXES | {".pdf"}
    )


@dataclass(frozen=True)
class Expanded:
    queued: int
    skipped: int
    documents: int

    def result(self) -> dict[str, object]:
        return {
            "corpus": SAMPLE_CORPUS,
            "queued": self.queued,
            "skipped": self.skipped,
            "documents": self.documents,
        }


def expand(
    cur: psycopg.Cursor, tenant: str, teams: list[str], requested_by: str | None
) -> Expanded:
    """Insert the sample documents and their ingest jobs for one tenant.

    Runs inside the caller's (fenced) transaction.
    """
    directory = corpus_root() / SAMPLE_CORPUS
    if not directory.is_dir():
        raise SampleUnavailable("the sample corpus is not installed with this worker")
    files = sample_files(directory)
    if not files:
        raise SampleUnavailable("the sample corpus is empty")
    have = set(teams)
    acls = acl_map(directory)
    queued = skipped = 0
    for path in files:
        data = path.read_bytes()
        acl = sorted(g for g in acls.get(path.name, []) if g in have)
        cur.execute(
            """
            INSERT INTO documents
                (tenant_id, title, source_uri, mime, acl, status, size_bytes,
                 content_sha256, created_by)
            VALUES (%s, %s, %s, %s, %s, 'pending', %s, %s, %s)
            ON CONFLICT DO NOTHING
            RETURNING id
            """,
            (
                tenant,
                title_for(path),
                sample_uri(SAMPLE_CORPUS, path.name),
                mime_for(path),
                acl,
                len(data),
                hashlib.sha256(data).hexdigest(),
                requested_by,
            ),
        )
        row = cur.fetchone()
        if row is None:
            skipped += 1
            continue
        cur.execute(
            "INSERT INTO ingest_jobs (document_id, kind, requested_by) VALUES (%s, 'ingest', %s)",
            (row[0], requested_by),
        )
        queued += 1
    cur.execute("SELECT seed_sample_directory(%s)", (tenant,))
    cur.execute(
        "SELECT count(*) FROM documents WHERE tenant_id = %s AND starts_with(source_uri, %s)",
        (tenant, SAMPLE_SCHEME),
    )
    count = cur.fetchone()
    return Expanded(queued=queued, skipped=skipped, documents=int(count[0]) if count else queued)
