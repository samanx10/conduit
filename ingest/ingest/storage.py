"""Read an uploaded document from wherever the gateway stored it.

documents.source_uri is an absolute path (STORAGE=local: the worker sees the
same directory), sample://<corpus>/<file> (the bundled sample corpus, read in
place) or s3://bucket/key (STORAGE=s3: any S3-compatible
store, e.g. AWS S3, Cloudflare R2, MinIO, or GCS through its interoperability
API). For s3:// the object is downloaded to a temporary file, so extraction
(PyMuPDF wants a path) works the same for both.

The S3 client is deliberately small: one signed GET, standard library only.
The worker needs no other S3 call, and boto3 would add botocore (tens of MB)
to the image for it. The signer is pinned by AWS's published SigV4 example in
tests/test_storage.py, and the gateway's Go signer by the same vector.

Settings, the same names the gateway reads:
    S3_ENDPOINT        default https://s3.<region>.amazonaws.com
    S3_REGION          default us-east-1 ("auto" for R2)
    S3_PATH_STYLE      true for MinIO and most self-hosted stores
    AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN (optional)
"""

from __future__ import annotations

import contextlib
import datetime as dt
import hashlib
import hmac
import os
import shutil
import tempfile
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Iterator, Mapping
from dataclasses import dataclass
from pathlib import Path, PurePosixPath

from ingest.extract import ExtractionError
from ingest.sample import SAMPLE_SCHEME
from ingest.sample import resolve as resolve_sample

EMPTY_SHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
TIMEOUT_SECONDS = 60


class StorageUnavailable(Exception):
    """The store could not be reached or failed; the job is retried."""


@dataclass(frozen=True)
class S3Settings:
    endpoint: str
    region: str
    path_style: bool
    access_key_id: str
    secret_access_key: str
    session_token: str = ""

    @classmethod
    def from_env(cls, env: Mapping[str, str] | None = None) -> S3Settings:
        env = os.environ if env is None else env
        region = env.get("S3_REGION", "").strip() or "us-east-1"
        endpoint = env.get("S3_ENDPOINT", "").strip() or f"https://s3.{region}.amazonaws.com"
        path_style = env.get("S3_PATH_STYLE", "false").strip().lower() in {"1", "true", "yes"}
        return cls(
            endpoint=endpoint.rstrip("/"),
            region=region,
            path_style=path_style,
            access_key_id=env.get("AWS_ACCESS_KEY_ID", "").strip(),
            secret_access_key=env.get("AWS_SECRET_ACCESS_KEY", "").strip(),
            session_token=env.get("AWS_SESSION_TOKEN", "").strip(),
        )


@contextlib.contextmanager
def local_copy(uri: str, s3: S3Settings | None = None) -> Iterator[Path]:
    """Yield a local path holding the document's bytes, cleaned up afterwards."""
    if uri.startswith(SAMPLE_SCHEME):
        # The bundled sample corpus (ingest/sample.py), read in place.
        yield resolve_sample(uri)
        return
    if not uri.startswith("s3://"):
        yield Path(uri)
        return
    bucket, _, key = uri.removeprefix("s3://").partition("/")
    if not bucket or not key:
        raise ExtractionError("source uri is not s3://bucket/key")
    settings = s3 or S3Settings.from_env()
    # Keep the suffix: extraction picks the parser from it.
    suffix = PurePosixPath(key).suffix
    with tempfile.TemporaryDirectory(prefix="conduit-ingest-") as tmp:
        path = Path(tmp) / f"source{suffix}"
        _download(settings, bucket, key, path)
        yield path


def _download(s3: S3Settings, bucket: str, key: str, dest: Path) -> None:
    if not s3.access_key_id or not s3.secret_access_key:
        # A deploy problem, not a bad file: keep the job for a fixed worker.
        raise StorageUnavailable("s3:// source but AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY unset")
    url, host = object_url(s3, bucket, key)
    headers = sign_v4("GET", url, host, {}, EMPTY_SHA256, s3, dt.datetime.now(dt.UTC))
    req = urllib.request.Request(url, headers=headers, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=TIMEOUT_SECONDS) as resp, dest.open("wb") as f:
            shutil.copyfileobj(resp, f)
    except urllib.error.HTTPError as exc:
        # Status only: an S3 error body can echo the request.
        if exc.code in (403, 404):
            # Missing or not ours: retrying cannot make it readable.
            raise ExtractionError(f"object storage returned {exc.code}") from None
        raise StorageUnavailable(f"object storage returned {exc.code}") from None
    except (urllib.error.URLError, OSError) as exc:
        raise StorageUnavailable(f"object storage unreachable: {exc}") from None


def object_url(s3: S3Settings, bucket: str, key: str) -> tuple[str, str]:
    """The request URL (path-style or virtual-hosted) and its Host header."""
    parts = urllib.parse.urlsplit(s3.endpoint)
    if parts.scheme not in {"http", "https"} or not parts.netloc:
        raise StorageUnavailable("S3_ENDPOINT must be an absolute http(s) URL")
    base = parts.path.rstrip("/")
    if s3.path_style:
        host, path = parts.netloc, f"{base}/{bucket}/{key}"
    else:
        host, path = f"{bucket}.{parts.netloc}", f"{base}/{key}"
    encoded = uri_encode(path, encode_slash=False)
    return f"{parts.scheme}://{host}{encoded}", host


def uri_encode(value: str, *, encode_slash: bool) -> str:
    safe = "-._~" if encode_slash else "-._~/"
    return urllib.parse.quote(value, safe=safe)


def sign_v4(
    method: str,
    url: str,
    host: str,
    headers: Mapping[str, str],
    payload_hash: str,
    s3: S3Settings,
    now: dt.datetime,
) -> dict[str, str]:
    """Return headers for a header-signed S3 request (AWS Signature Version 4)."""
    amz_date = now.strftime("%Y%m%dT%H%M%SZ")
    day = amz_date[:8]
    out = dict(headers)
    out["x-amz-date"] = amz_date
    out["x-amz-content-sha256"] = payload_hash
    if s3.session_token:
        out["x-amz-security-token"] = s3.session_token

    canon = {"host": host} | {k.lower(): " ".join(v.split()) for k, v in out.items()}
    names = sorted(canon)
    canonical_headers = "".join(f"{k}:{canon[k]}\n" for k in names)
    signed_headers = ";".join(names)

    parts = urllib.parse.urlsplit(url)
    query = urllib.parse.parse_qsl(parts.query, keep_blank_values=True)
    canonical_query = "&".join(
        f"{uri_encode(k, encode_slash=True)}={uri_encode(v, encode_slash=True)}"
        for k, v in sorted(query)
    )
    path = parts.path or "/"
    canonical = "\n".join(
        [method, path, canonical_query, canonical_headers, signed_headers, payload_hash]
    )
    scope = f"{day}/{s3.region}/s3/aws4_request"
    to_sign = "\n".join(
        ["AWS4-HMAC-SHA256", amz_date, scope, hashlib.sha256(canonical.encode()).hexdigest()]
    )
    key = _hmac(("AWS4" + s3.secret_access_key).encode(), day)
    for part in (s3.region, "s3", "aws4_request"):
        key = _hmac(key, part)
    signature = hmac.new(key, to_sign.encode(), hashlib.sha256).hexdigest()
    out["Authorization"] = (
        f"AWS4-HMAC-SHA256 Credential={s3.access_key_id}/{scope}, "
        f"SignedHeaders={signed_headers}, Signature={signature}"
    )
    return out


def _hmac(key: bytes, msg: str) -> bytes:
    return hmac.new(key, msg.encode(), hashlib.sha256).digest()
