"""The worker's settings, read once at startup and checked all together.

Without CONDUIT_DEV=1 the worker refuses to start on a missing DATABASE_URL
(no silent fallback to a laptop's localhost database) or on any setting that
doesn't parse, and it lists every problem at once rather than the first one
(audit CBE-24). With CONDUIT_DEV=1 the localhost default is allowed and logs
default to text.

    DATABASE_URL                   required outside dev; the runtime login
                                   (conduit_ingest_login), never the owner
    INGEST_LEASE_SECONDS           60   a silent worker loses its job after this
    INGEST_JOB_TIMEOUT_SECONDS     300  extraction + chunking budget per file; 0
                                        runs it in-process with no timeout
    INGEST_JOB_BUDGET_SECONDS      2x the timeout: the heartbeat stops renewing a
                                        job past this, so a hung worker loses it
    INGEST_SHUTDOWN_GRACE_SECONDS  8    on SIGTERM, how long the job in hand may
                                        keep going before its lease is handed back
    INGEST_MAX_CHUNKS / _CHARS / _PAGES   per-document caps (extract.py, worker.py)
    LOG_FORMAT                     json (default) or text
"""

from __future__ import annotations

import os
from collections.abc import Mapping
from dataclasses import dataclass

DEV_DATABASE_URL = "postgres://conduit:conduit@127.0.0.1:15433/conduit"


class ConfigError(Exception):
    """One or more settings are missing or invalid; the message lists them all."""

    def __init__(self, problems: list[str]):
        self.problems = problems
        super().__init__("invalid ingest worker configuration:\n  - " + "\n  - ".join(problems))


@dataclass(frozen=True)
class Config:
    dev: bool
    database_url: str
    lease_seconds: int
    job_timeout_seconds: int
    job_budget_seconds: int
    shutdown_grace_seconds: float
    log_format: str

    def summary(self) -> dict[str, object]:
        """What the worker logs at startup: every setting, no secret."""
        return {
            "dev": self.dev,
            "database": redact_url(self.database_url),
            "lease_seconds": self.lease_seconds,
            "job_timeout_seconds": self.job_timeout_seconds,
            "job_budget_seconds": self.job_budget_seconds,
            "shutdown_grace_seconds": self.shutdown_grace_seconds,
            "log_format": self.log_format,
        }


def load(env: Mapping[str, str] | None = None) -> Config:
    env = os.environ if env is None else env
    problems: list[str] = []
    dev = env.get("CONDUIT_DEV", "").strip() == "1"

    url = env.get("DATABASE_URL", "").strip()
    if not url:
        if dev:
            url = DEV_DATABASE_URL
        else:
            problems.append(
                "DATABASE_URL is required (the ingest runtime login, e.g. "
                "postgres://conduit_ingest_login:...@host:5432/conduit); "
                "set CONDUIT_DEV=1 to use the local dev database"
            )
    elif not (url.startswith(("postgres://", "postgresql://")) or "=" in url):
        problems.append("DATABASE_URL must be a postgres:// URL or a key=value conninfo string")

    def integer(name: str, default: int, minimum: int) -> int:
        raw = env.get(name, "").strip()
        if not raw:
            return default
        try:
            value = int(raw)
        except ValueError:
            problems.append(f"{name} must be a whole number, got {raw!r}")
            return default
        if value < minimum:
            problems.append(f"{name} must be at least {minimum}, got {value}")
        return value

    lease = integer("INGEST_LEASE_SECONDS", 60, 1)
    timeout = integer("INGEST_JOB_TIMEOUT_SECONDS", 300, 0)
    budget = integer("INGEST_JOB_BUDGET_SECONDS", max(timeout * 2, 600), 1)
    if timeout and budget < timeout:
        problems.append(
            f"INGEST_JOB_BUDGET_SECONDS ({budget}) must be at least "
            f"INGEST_JOB_TIMEOUT_SECONDS ({timeout})"
        )
    grace_raw = env.get("INGEST_SHUTDOWN_GRACE_SECONDS", "").strip()
    grace = 8.0
    if grace_raw:
        try:
            grace = float(grace_raw)
            if grace < 0:
                problems.append("INGEST_SHUTDOWN_GRACE_SECONDS must not be negative")
        except ValueError:
            problems.append(f"INGEST_SHUTDOWN_GRACE_SECONDS must be a number, got {grace_raw!r}")
    # Read by extract.py and worker.py at import; checked here so a typo is
    # reported with everything else instead of as a traceback.
    integer("INGEST_MAX_CHUNKS", 20000, 1)
    integer("INGEST_MAX_CHARS", 5_000_000, 1)
    integer("INGEST_MAX_PAGES", 2000, 1)

    log_format = env.get("LOG_FORMAT", "").strip().lower() or ("text" if dev else "json")
    if log_format not in {"json", "text"}:
        problems.append(f"LOG_FORMAT must be json or text, got {log_format!r}")

    endpoint = env.get("S3_ENDPOINT", "").strip()
    if endpoint and not endpoint.startswith(("https://", "http://")):
        problems.append("S3_ENDPOINT must be an absolute http(s) URL")

    if problems:
        raise ConfigError(problems)
    return Config(
        dev=dev,
        database_url=url,
        lease_seconds=lease,
        job_timeout_seconds=timeout,
        job_budget_seconds=budget,
        shutdown_grace_seconds=grace,
        log_format=log_format,
    )


def redact_url(url: str) -> str:
    """host:port/dbname as user, without the password."""
    try:
        from psycopg.conninfo import conninfo_to_dict

        info = conninfo_to_dict(url)
    except Exception:  # noqa: BLE001 - a summary must never raise
        return "(unparseable)"
    user = info.get("user", "?")
    host = info.get("host", "localhost")
    port = info.get("port", "5432")
    db = info.get("dbname", "?")
    return f"{user}@{host}:{port}/{db}"
