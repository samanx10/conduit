# Conduit gateway image. Build from the repo root (it needs db/migrations):
#   docker build -f gateway/Dockerfile -t conduit-gateway .
# One image, three binaries: the server (default), the migration job
#   /usr/local/bin/migrate -dir /migrations up
# and a local-development agent seeder (docs/TRACEBASE.md)
#   /usr/local/bin/seed-agent -tenant <workspace id>
FROM golang:1.27-alpine AS build
WORKDIR /src
# Dependencies first: this layer is reused until go.mod or go.sum change.
COPY gateway/go.mod gateway/go.sum ./
RUN go mod download
COPY gateway/ ./
# Static binaries (no cgo), so the runtime image needs no libc.
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/gateway ./cmd/gateway \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/seed-agent ./cmd/seed-agent

# No shell, no package manager, runs as uid 65532.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/gateway /out/migrate /out/seed-agent /usr/local/bin/
COPY db/migrations /migrations
ENV ADDR=:8080
EXPOSE 8080
USER nonroot:nonroot
CMD ["/usr/local/bin/gateway"]
