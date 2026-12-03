# syntax=docker/dockerfile:1.4
FROM cgr.dev/chainguard/go:latest-dev AS builder

LABEL org.opencontainers.image.authors="support@poma-ai.com"
LABEL org.opencontainers.image.source="https://github.com/poma-ai/index4ai-mcp"
LABEL org.opencontainers.image.description="index4.ai MCP"

WORKDIR /app

# Cache deps (layer before source for better caching)
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .

# Static binary: CGO_ENABLED=0 for portability.
# -ldflags="-s -w" strips debug symbols (~20-30% smaller).
# -trimpath for reproducible builds.
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build \
    -ldflags="-s -w" \
    -trimpath \
    -o index4ai-mcp .

FROM cgr.dev/chainguard/static:latest AS runner

LABEL org.opencontainers.image.authors="support@poma-ai.com"
LABEL org.opencontainers.image.source="https://github.com/poma-ai/index4ai-mcp"
LABEL org.opencontainers.image.description="index4.ai MCP"

# static includes CA certs for HTTPS (api.index4.ai)
USER nonroot:nonroot

COPY --from=builder --chown=nonroot:nonroot /app/index4ai-mcp /app/index4ai-mcp

EXPOSE 8080

ENTRYPOINT ["/app/index4ai-mcp", "-http", ":8080"]
