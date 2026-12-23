# Conduit's embeddings sidecar. Build from embedder/:  docker build -t conduit-embedder .
#
# The model files are baked in: downloaded at the pinned Hugging Face revision
# in the first stage, every file checked against models.json's sha256, so the
# running container needs no network and serves the same bytes everywhere.
# Runs as a non-root user and works on a read-only filesystem.

# Stage 1: the models. Standard library only (embedder.fetch).
FROM python:3.13-slim AS models
WORKDIR /src
COPY models.json ./
COPY embedder/__init__.py embedder/manifest.py embedder/fetch.py ./embedder/
ARG EMBEDDER_MODELS=leaf-ir
RUN python -m embedder.fetch --models "$EMBEDDER_MODELS" --dir /models

# Stage 2: the runtime.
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

COPY models.json ./
COPY embedder ./embedder
COPY --from=models /models /models

ENV EMBEDDER_MODEL_DIR=/models \
    EMBEDDER_MODELS=leaf-ir \
    EMBEDDER_ADDR=0.0.0.0:8090

# Never run as root in the container.
RUN useradd --system --uid 10001 conduit
USER conduit

EXPOSE 8090
HEALTHCHECK --interval=5s --timeout=3s --retries=20 \
    CMD ["python", "-c", "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8090/healthz', timeout=2)"]
CMD ["python", "-m", "embedder.server"]
