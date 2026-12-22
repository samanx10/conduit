# Conduit ingest worker image. Build from ingest/:  docker build -t conduit-ingest .
# The default drains the queue once and exits, for hosts that run the worker as
# a scheduled job. Compose (and any long-running host) overrides the command to
# poll forever: `python -m ingest.worker`.
FROM python:3.13-slim

# uv, pinned so image builds are reproducible.
COPY --from=ghcr.io/astral-sh/uv:0.13.10 /uv /usr/local/bin/uv

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    UV_COMPILE_BYTECODE=1 \
    UV_LINK_MODE=copy \
    UV_PROJECT_ENVIRONMENT=/opt/venv \
    PATH="/opt/venv/bin:$PATH"

WORKDIR /srv

# Dependencies first: this layer is reused until pyproject.toml or uv.lock change.
COPY pyproject.toml uv.lock ./
RUN uv sync --locked --no-dev --no-install-project

COPY ingest ./ingest
# The demo corpus, so `python -m ingest.seed` works inside the container.
COPY corpus ./corpus

# Never run as root in the container.
RUN useradd --system --uid 10001 conduit
USER conduit

CMD ["python", "-m", "ingest.worker", "--drain"]
