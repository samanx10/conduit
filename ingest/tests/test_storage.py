"""s3:// sources: the signer, a fake S3 over HTTP, the worker end to end, and
(opt-in) a real S3-compatible server.

The real-server test needs S3_TEST_ENDPOINT, S3_TEST_ACCESS_KEY and
S3_TEST_SECRET_KEY (`docker compose --profile s3 up -d --wait s3`); it skips
otherwise. The worker tests need the database, like test_worker.py.
"""

from __future__ import annotations

import datetime as dt
import hashlib
import http.server
import os
import threading
import urllib.request
import uuid
from collections.abc import Iterator

import psycopg
import pytest

from ingest.db import connect, read_settings
from ingest.extract import ExtractionError
from ingest.storage import (
    EMPTY_SHA256,
    S3Settings,
    StorageUnavailable,
    local_copy,
    object_url,
    sign_v4,
)
from ingest.worker import run_once

DOC = b"# Runbook\n\nRestart the VPN gateway, then check the tunnel status page.\n"


def test_sign_v4_matches_the_aws_example():
    # "Example: GET Object" from the Amazon S3 API reference (SigV4, header auth).
    # The gateway's Go signer is pinned by the same vector.
    s3 = S3Settings(
        endpoint="https://s3.amazonaws.com",
        region="us-east-1",
        path_style=False,
        access_key_id="AKIAIOSFODNN7EXAMPLE",
        secret_access_key="wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
    )
    headers = sign_v4(
        "GET",
        "https://examplebucket.s3.amazonaws.com/test.txt",
        "examplebucket.s3.amazonaws.com",
        {"Range": "bytes=0-9"},
        EMPTY_SHA256,
        s3,
        dt.datetime(2013, 5, 24, tzinfo=dt.UTC),
    )
    assert headers["Authorization"] == (
        "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, "
        "SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, "
        "Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
    )


def test_object_url_styles_and_encoding():
    path_style = S3Settings("http://minio:9000", "us-east-1", True, "a", "b")
    assert object_url(path_style, "uploads", "acme/a b+c.md") == (
        "http://minio:9000/uploads/acme/a%20b%2Bc.md",
        "minio:9000",
    )
    hosted = S3Settings("https://s3.eu-west-1.amazonaws.com", "eu-west-1", False, "a", "b")
    assert object_url(hosted, "uploads", "acme/x.pdf") == (
        "https://uploads.s3.eu-west-1.amazonaws.com/acme/x.pdf",
        "uploads.s3.eu-west-1.amazonaws.com",
    )


def test_settings_default_to_aws_in_the_region():
    s3 = S3Settings.from_env({"S3_REGION": "eu-central-1", "AWS_ACCESS_KEY_ID": "k"})
    assert s3.endpoint == "https://s3.eu-central-1.amazonaws.com"
    assert s3.path_style is False


def test_a_local_path_is_used_as_is(tmp_path):
    path = tmp_path / "doc.md"
    path.write_bytes(DOC)
    with local_copy(str(path)) as got:
        assert got == path


class FakeS3(http.server.BaseHTTPRequestHandler):
    objects: dict[str, bytes] = {}

    def do_GET(self) -> None:  # noqa: N802 - http.server naming
        auth = self.headers.get("Authorization", "")
        if not auth.startswith("AWS4-HMAC-SHA256 Credential=test-access/"):
            self.send_response(403)
            self.end_headers()
            return
        if self.path == "/uploads/acme/broken.md":
            self.send_response(503)
            self.end_headers()
            return
        body = self.objects.get(self.path)
        if body is None:
            self.send_response(404)
            self.end_headers()
            return
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args: object) -> None:
        pass


@pytest.fixture
def fake_s3(monkeypatch) -> Iterator[S3Settings]:
    FakeS3.objects = {"/uploads/acme/runbook.md": DOC}
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), FakeS3)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    endpoint = f"http://127.0.0.1:{server.server_address[1]}"
    # The worker reads its settings from the environment, like in production.
    for k, v in {
        "S3_ENDPOINT": endpoint,
        "S3_PATH_STYLE": "true",
        "S3_REGION": "us-east-1",
        "AWS_ACCESS_KEY_ID": "test-access",
        "AWS_SECRET_ACCESS_KEY": "test-secret",
    }.items():
        monkeypatch.setenv(k, v)
    yield S3Settings.from_env()
    server.shutdown()


def test_an_s3_object_is_downloaded_with_its_suffix(fake_s3):
    with local_copy("s3://uploads/acme/runbook.md") as path:
        assert path.suffix == ".md"
        assert path.read_bytes() == DOC
        tmp = path
    assert not tmp.exists(), "the temporary copy must be removed"


def test_s3_failures_are_permanent_or_retried(fake_s3):
    with pytest.raises(ExtractionError), local_copy("s3://uploads/acme/missing.md"):
        pass
    with pytest.raises(StorageUnavailable), local_copy("s3://uploads/acme/broken.md"):
        pass
    no_creds = S3Settings(fake_s3.endpoint, "us-east-1", True, "", "")
    with pytest.raises(StorageUnavailable), local_copy("s3://uploads/acme/runbook.md", no_creds):
        pass
    with pytest.raises(ExtractionError), local_copy("s3://uploads"):
        pass


# --- The worker, end to end ------------------------------------------------


@pytest.fixture
def db():
    try:
        with connect() as c:
            settings = read_settings(c)
    except psycopg.OperationalError as exc:
        pytest.skip(f"database not available: {exc}")
    tenant = f"test_{uuid.uuid4().hex[:8]}"
    with connect() as c:
        with c.cursor() as cur:
            cur.execute("INSERT INTO tenants (id, name) VALUES (%s, %s)", (tenant, tenant))
        c.commit()
        yield c, settings, tenant
    with connect() as c, c.cursor() as cur:
        cur.execute("DELETE FROM tenants WHERE id = %s", (tenant,))
        c.commit()


def _queue(conn: psycopg.Connection, tenant: str, uri: str) -> str:
    with conn.cursor() as cur:
        cur.execute(
            "INSERT INTO documents (tenant_id, title, source_uri, mime) "
            "VALUES (%s, 'Runbook', %s, 'text/markdown') RETURNING id",
            (tenant, uri),
        )
        row = cur.fetchone()
        assert row is not None
        cur.execute("INSERT INTO ingest_jobs (document_id) VALUES (%s)", (row[0],))
    conn.commit()
    return str(row[0])


def _state(conn: psycopg.Connection, document_id: str) -> tuple[str, str | None, int]:
    with conn.cursor() as cur:
        cur.execute("SELECT status, error FROM documents WHERE id = %s", (document_id,))
        doc = cur.fetchone()
        cur.execute("SELECT count(*) FROM chunks WHERE document_id = %s", (document_id,))
        count = cur.fetchone()
    assert doc is not None and count is not None
    return doc[0], doc[1], count[0]


def _drain(conn: psycopg.Connection, settings) -> None:
    while run_once(conn, settings):
        pass


def test_the_worker_ingests_an_s3_document(fake_s3, db):
    conn, settings, tenant = db
    ok = _queue(conn, tenant, "s3://uploads/acme/runbook.md")
    gone = _queue(conn, tenant, "s3://uploads/acme/missing.md")
    _drain(conn, settings)
    status, error, chunks = _state(conn, ok)
    assert (status, error) == ("ready", None) and chunks >= 1
    status, error, chunks = _state(conn, gone)
    assert status == "failed" and error == "object storage returned 404" and chunks == 0


# --- A real S3-compatible server (opt-in) ------------------------------------


def _minio() -> S3Settings:
    endpoint = os.environ.get("S3_TEST_ENDPOINT", "")
    if not endpoint:
        pytest.skip("S3_TEST_ENDPOINT not set")
    return S3Settings(
        endpoint=endpoint.rstrip("/"),
        region="us-east-1",
        path_style=True,
        access_key_id=os.environ["S3_TEST_ACCESS_KEY"],
        secret_access_key=os.environ["S3_TEST_SECRET_KEY"],
    )


def _signed(s3: S3Settings, method: str, bucket: str, key: str = "", body: bytes = b"") -> int:
    if key:
        url, host = object_url(s3, bucket, key)
    else:
        url, host = f"{s3.endpoint}/{bucket}", s3.endpoint.split("://", 1)[1]
    payload = hashlib.sha256(body).hexdigest()
    headers = sign_v4(method, url, host, {}, payload, s3, dt.datetime.now(dt.UTC))
    req = urllib.request.Request(url, data=body or None, headers=headers, method=method)
    with urllib.request.urlopen(req, timeout=10) as resp:
        return resp.status


def test_the_worker_reads_from_a_real_s3_server(db, monkeypatch):
    s3 = _minio()
    bucket = f"conduit-ingest-{uuid.uuid4().hex[:8]}"
    key = "acme/vpn runbook.md"
    _signed(s3, "PUT", bucket)
    try:
        _signed(s3, "PUT", bucket, key, DOC)
        for k, v in {
            "S3_ENDPOINT": s3.endpoint,
            "S3_PATH_STYLE": "true",
            "AWS_ACCESS_KEY_ID": s3.access_key_id,
            "AWS_SECRET_ACCESS_KEY": s3.secret_access_key,
        }.items():
            monkeypatch.setenv(k, v)
        conn, settings, tenant = db
        document_id = _queue(conn, tenant, f"s3://{bucket}/{key}")
        _drain(conn, settings)
        status, error, chunks = _state(conn, document_id)
        assert (status, error) == ("ready", None) and chunks >= 1

        wrong = S3Settings(s3.endpoint, s3.region, True, s3.access_key_id, "not-the-secret")
        with pytest.raises(ExtractionError, match="403"), local_copy(f"s3://{bucket}/{key}", wrong):
            pass
    finally:
        _signed(s3, "DELETE", bucket, key)
        _signed(s3, "DELETE", bucket)
