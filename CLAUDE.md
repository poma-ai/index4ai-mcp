# CLAUDE.md

`index4ai-mcp` is a hosted [Model Context Protocol](https://modelcontextprotocol.io) server wrapping the index4.ai API (the retrieval product formerly called POMA Grill, now served on its own host and paths). It runs only as a streamable-HTTP server behind the gateway at `mcp.index4.ai` / `mcp-dev.index4.ai`. There is no stdio or local mode. Tools: `index4ai_ingest` (+ `_sync`, `_batch`, `_resume`, `_upload_url`), `index4ai_search`, `index4ai_jobs_status`, `index4ai_docs_list`, `index4ai_attributes`, `index4ai_projects`, `index4ai_explain`.

`plugins/index4ai/` is the agent plugin (skills + MCP declaration pointing at `mcp.index4.ai`), listed by `.claude-plugin/marketplace.json`; its skills document the tool surface, so update them when tools change. Go identifiers still say `Grill` (`GrillError`, `grillClient`, `grill*.go`); the service is called index4.ai, and every user-facing name, description and message says so. Identifiers that cannot carry a dot keep `index4ai`: tool names (`index4ai_search`), skill names (`index4ai-add-documents`), the plugin, marketplace and MCP server key, the repo and image, and the `/index4ai/v1` path. Log messages (`slog`) also still say `index4ai`.

Anthropic's plugin directory refuses a plugin whose skill tells the agent to run text that a server returns. Tool results are therefore data only, never a ready-made command, and a skill writes every shell command itself: the server may supply only an address or a token, carried in single quotes. The signed upload in `index4ai-add-documents` is the worked case.

## Commands

```bash
go build ./... && go vet ./... && go test ./...
go run . -http 127.0.0.1:8080
```

Tests are offline (`httptest` stubs). They point `POMA_API_BASE_URL` at the stub, so stub paths are `/index4ai/v1/...`.
The `tools` tests also run under a no-live-API guard (`tools/no_live_api_test.go`): `TestMain` clears key and project env vars, points the default API host at a dead stub, and installs a loopback-only dialer on every client `grillClient` builds, so any request that would leave the machine fails the run.

## API surface

All calls go to `apiBaseURL()` = `https://api.index4.ai/v1` (`tools/common.go`; `/index4ai/v1` on a non-index4.ai host such as the test stubs, where `/v1` is the retired POMA API v1), wrappers in `tools/grill_client.go`:

| Call | Path |
|------|------|
| ingest (file, `X-Remote-URL` or `X-Upload-ID`) | `POST /ingest` |
| mint a signed upload (`tools/ingest_upload_url.go`) | `POST /ingest/upload-url` |
| search / search in doc | `POST /search`, `POST /searchInDoc` |
| list docs | `GET /docs?limit=100&cursor=` |
| attributes | `GET /attributes` |
| projects | `GET /projects?product=grill`, `GET /projects/info` (project keys) |
| job status poll | `GET /jobs/{job_id}/status` |

Two footguns:
- The status SSE stream is not under the API version path. It is `https://api.index4.ai/status/v1/jobs/{job_id}`, derived from the API origin (`statusAPIBaseURL`).
- OAuth is not on the index4.ai host. `api(-dev).index4.ai/.well-known/oauth-authorization-server` answers with issuer `https://api(-dev).poma-ai.com`, so the protected-resource metadata advertises that host (`POMA_AUTH_SERVER_URL`, else derived from `POMA_API_BASE_URL` by mapping `.index4.ai` to `.poma-ai.com`), never the API host. A fixed prod default would put dev users on the prod login.

The API still names the job-status dedup object `grill` (`grill.doc_id` etc.), so tool output and descriptions keep that key.

## Auth

Per-call `token` argument, else the `x-api-key` / `Authorization: Bearer` header (`tools/common.go:getToken`). There is deliberately no server-side `POMA_API_KEY` fallback: the server is multi-tenant. When `POMA_API_JWT_SECRET` is set, `oauth.RequireBearer` verifies OAuth JWTs on `/`; non-JWT bearer tokens pass through as API keys.

## Deploy

Pushes to `main` that change image inputs build `ghcr.io/poma-ai/index4ai-mcp:<short-sha>`. The container runs `/app/index4ai-mcp`. Env vars are listed in `README.md`.

## Domain

User-facing links point to `https://console.index4.ai` (dev `console-dev.index4.ai`) through `consoleURL()`; never hardcode it. Company domain is `poma-ai.com`.
