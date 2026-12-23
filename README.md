# index4.ai MCP

A hosted [Model Context Protocol](https://modelcontextprotocol.io) server for the [index4.ai](https://index4.ai) context engine. Ingest documents and run semantic search from any MCP client (Claude Code, Claude Desktop, Cursor, or your own agent).

The server is meant to run at **`https://mcp.index4.ai`** (dev: `https://mcp-dev.index4.ai`). It talks to the index4.ai API at `https://api.index4.ai/v1`. There is no local or stdio mode.

## Connect your agent

Auth is OAuth 2.0. On first connect the client gets a `401` with a `WWW-Authenticate` challenge and walks you through a browser login. MCP SDKs handle Dynamic Client Registration, authorize, token exchange and refresh automatically.

**Claude Code / Claude Desktop**
```json
{
  "mcpServers": {
    "index4ai": {
      "type": "http",
      "url": "https://mcp.index4.ai"
    }
  }
}
```

**Cursor** (`~/.cursor/mcp.json`)
```json
{
  "mcpServers": {
    "index4ai": {
      "url": "https://mcp.index4.ai"
    }
  }
}
```

To use an API key instead of OAuth, add `"headers": { "x-api-key": "your-api-key" }` (or `"Authorization": "Bearer your-api-key"`). Keys are created in the index4.ai console (`console.index4.ai`, dev `console-dev.index4.ai`; the prod console is not live yet).

## Agent plugin

`plugins/index4ai/` packages the MCP declaration with three skills (`index4ai-add-documents`, `index4ai-search-project`, `index4ai-search-document`). Claude Code: `claude plugin install index4ai --marketplace poma-ai/index4ai-mcp` (2.1.292 or later), or `claude plugin marketplace add poma-ai/index4ai-mcp && claude plugin install index4ai@index4ai`. Other clients: `npx plugins add https://github.com/poma-ai/index4ai-mcp`, or see `plugins/index4ai/MANUAL.md`.

## Typical workflow

1. `index4ai_ingest_sync` (or `index4ai_ingest`) with `file_base64` for small files, `url` for anything large that is online, or `upload_id` for a large local file (see [Large uploads](#large-uploads-signed-upload-url-and-post-ingest-upload)). Note the returned `job_id`. It is the `doc_id` once done, unless the result carries a `grill` object; then `grill.doc_id` is the document (see [Dedup and re-ingest](#dedup-and-re-ingest)).
2. `index4ai_search` with a question. Pass the `doc_id` as `doc_filter` to restrict to one document.

## Tools

| Tool | What it does |
|------|-------------|
| `index4ai_explain` | Explanation of how index4.ai works: ingest flow, search, result format, API key setup. No arguments or auth. |
| `index4ai_ingest` | Starts ingest and returns `job_id` after upload. Does not wait for indexing. |
| `index4ai_ingest_sync` | Ingest and wait until the job reaches a terminal state. Returns `job_id` and status `events`. |
| `index4ai_ingest_upload_url` | Mint a signed upload URL for a large local file. The caller PUTs the bytes straight to index4.ai storage, then claims them with `upload_id` on an ingest tool. Nothing is ingested until the claim. |
| `index4ai_ingest_batch` | Ingest up to 50 documents (`url`, `upload_id` or `file_base64` each) with bounded upload concurrency. Returns one `job_id` or error per item, in input order. Does not wait for indexing. |
| `index4ai_ingest_resume` | Reconnect to an in-progress job's status stream and wait until terminal. |
| `index4ai_jobs_status` | Status snapshots for up to 50 jobs in one call. No streaming. |
| `index4ai_search` | Hybrid search returning concatenated context text for RAG. `doc_filter` restricts to one document. |
| `index4ai_docs_list` | All documents in the project (pages through the API internally). Metadata only. |
| `index4ai_attributes` | Typed attribute names declared in the project, their types and `max_names`. Call before passing `attributes` to an ingest tool and before building `attribute_filters`. |
| `index4ai_projects` | Accessible projects with their `project_id`. With a project API key, just the bound project. |

Every tool accepts an optional `token` (overrides the header credential). All except `index4ai_explain`, `index4ai_ingest_resume`, `index4ai_jobs_status` and `index4ai_projects` accept an optional `project_id`, needed only with an account-level key.

### `index4ai_ingest_batch` arguments

`items` (required, 1 to 50): each item has exactly one of `url`, `upload_id` or `file_base64`, plus an optional `filename`. `concurrency` (default 5, max 10; use 1 on free-tier accounts). `attributes`, `attribute_schema` and `project_id` behave as for `index4ai_ingest` and apply to every item. There is no `file_paths` argument: the hosted server cannot read the caller's disk, so local files go in as `file_base64` (all items together must fit the MCP request body limit), as an `upload_id` from `index4ai_ingest_upload_url` (one mint and upload per file), or are hosted and passed as `url`.

The result has `results[]` (`index`, `name`, and either `job_id` or `error`/`code`/`retryable`), `submitted_count`, `failed_count`, `quota_exceeded_count` and `scope`. Items refused with `too_many_jobs` carry `quota_exceed: true` and were not ingested; retry only those once running jobs finish.

### `index4ai_ingest` / `index4ai_ingest_sync` arguments

Provide exactly one of `file_base64`, `url` or `upload_id`.

| Argument | Type | Description |
|----------|------|-------------|
| `file_base64` | string | Standard base64 of the file bytes. Bounded by the MCP request body limit (~12 MiB of file by default). |
| `url` | string | Remote URL the index4.ai API fetches and ingests. The MCP does not download it. Use for large files. |
| `upload_id` | string | The `upload_id` from `index4ai_ingest_upload_url`, after the file was uploaded to the signed URL. Starts the job on that object in place. Retrying the same claim returns the same job and charges once. `filename` is ignored. |
| `filename` | string | Original basename (e.g. `report.pdf`). Inferred from content when omitted. |
| `attributes` | object | Typed document attributes, `{name: value}`. Values are strings, numbers, booleans, or non-empty arrays of one kind. Names match `^[a-z0-9_]{1,64}$`, are permanent per project and count against `max_names`. Sent as `X-Attributes`, capped at 64 names and 2048 characters. |
| `attribute_schema` | object | Type declarations `{name: {"type": "<type>"}}` for names in `attributes`, only where the value cannot say the type (`encrypted_text` always, `datetime` for a new name, the array type of an empty array). |
| `labels` | object | Legacy, being retired in favour of `attributes`. Sent as the `labels` attribute: each `{key: value}` pair becomes a `"key:value"` string in `attributes.labels` (sorted by key, after any `labels` you pass in `attributes`, duplicates dropped); no `X-Labels` header. index4.ai types `labels` as `[]encrypted_text` (matched by token) unless the project already owns `labels` with another type, which then governs (an incompatible one fails at index4.ai). Labels share the attribute limits: 64 elements, 64 names, 2048 characters of `X-Attributes`. Avoid `:` in keys. |

### `index4ai_search` arguments

| Argument | Type | Description |
|----------|------|-------------|
| `query` | string | Natural-language query (required). |
| `doc_filter` | string | `doc_id` to restrict the search to one document (routes to `/searchInDoc`). |
| `exclude_doc_ids` | array of string | Doc ids to exclude (max 100). |
| `attribute_filters` | array | `{attr, op, value}` clauses, ANDed. A filter on a name the project never used matches nothing. |
| `return_assets` | boolean | Return cited documents' figures/tables in `assets`, keyed by `doc_id`. |

Result count is bounded server-side by relevance and a token budget. There is no `top_k`.

### Dedup and re-ingest

When the API reports the outcome, `index4ai_ingest_sync`, `index4ai_ingest_resume` and each `index4ai_jobs_status` result carry a `grill` object (the API's field name): `{"deduplicated": bool, "doc_id": string, "replaced_doc_ids": [string]}`.

- New content: `deduplicated: false`, no `replaced_doc_ids`. `doc_id` = `job_id`.
- Unchanged file, same conversion build: `deduplicated: true`. Nothing new was stored; `doc_id` names the existing document. Use that id as `doc_filter`.
- Unchanged file, newer conversion build: `deduplicated: false`, and `replaced_doc_ids` lists the documents this job replaces.

### Errors

On error the MCP result has `isError: true`, a prose `error`, and a stable `code` (`missing_token`, `invalid_input`, `auth_expired`, `payment_required` (credits exhausted, subscription ended, or an unrecognised billing refusal), `storage_cap_exceeded`, `orga_subscription_required`, `project_protected`, `forbidden`, `too_many_jobs`, `fair_use_ingest_stopped`, `fair_use_search_throttled`, `upstream_error`, `transport_error`, `parse_error`, `job_failed`, `stream_error`, `upload_claim_in_progress` (transient), `upload_unsupported` (signed uploads are off on this deployment)). Retry only when `retryable` is true, after `retry_after_seconds`. Refusals are classified by the API's `reason`, not the status code: a storage or file cap (402) is not a credit shortfall, and a fair-use ingest pause (429) is not job capacity. A throttled search whose `retry_after_seconds` is 10 or less is retried inside the tool (up to twice, waiting exactly that long). A longer hint is returned at once as `fair_use_search_throttled` with the full delay.

## Large uploads: signed upload URL and `POST /ingest-upload`

### Signed upload (`index4ai_ingest_upload_url`)

For a large local file with no public URL. The bytes go from the caller's machine to the index4.ai input bucket and never pass through this server or a model context.

1. `index4ai_ingest_upload_url` with `filename` and the exact `size_bytes` (and optionally `content_type`). The answer has `upload_id`, `method` (`PUT`), `url`, `headers`, `expires_at` and `max_bytes` (512 MiB by default). It is data only: no command comes back. The server refuses an answer that is not an https URL with `PUT` and plain headers, or whose URL holds a quote, a backslash or a non-ASCII character (`parse_error`).
2. From a POSIX shell (sh, bash, zsh) on the machine that holds the file, upload it with a command you write yourself:

   ```bash
   curl -sS --fail -g -o /dev/null -w '%{http_code}\n' -X PUT -H 'Content-Type: CONTENT_TYPE' -H 'x-goog-content-length-range: 1,SIZE_BYTES' -H 'x-goog-if-generation-match: 0' -T 'FILE_PATH' 'SIGNED_URL'
   ```

   `FILE_PATH` is the local file (write a `'` in it as `'\''`). `CONTENT_TYPE` and `SIZE_BYTES` are the values sent in step 1; drop the `Content-Type` header when no `content_type` was sent. `SIGNED_URL` is the returned `url`, the only piece of the answer that goes into the command. The returned `headers` are for checking: if they differ from the ones in the command, do not upload. Nothing taken from the answer is run.

   The command must print `200`. `-g` keeps curl from globbing brackets in the path and URL. The signature pins the method, these headers and a size limit. A PUT that answered 200 cannot be repeated (a second one answers 412, which on a retry means the first one landed); one that failed in transit can be retried. The URL is a credential: keep it out of logs.
3. `index4ai_ingest` / `index4ai_ingest_sync` (or a batch item) with `upload_id`, and the same `project_id`. `attributes` apply as for any ingest.

Credit, fair-use and plan checks run at the mint, so a refusal costs no transfer. Byte-level plan storage is checked at the claim. An unclaimed upload can be claimed until an hour after `expires_at` and is removed later. A `.zip` is refused (`invalid_input`): extract it and ingest the files individually. A retried claim returns the existing job, so `attributes` passed on the retry are not applied. The mint answers `501` (`upload_unsupported`) on a deployment without signed uploads.

### `POST /ingest-upload`

Uploads a file without going through an MCP message. Same auth as MCP (`x-api-key` or `Authorization: Bearer`). Optional `X-Project-ID` is forwarded.

- Raw body (`application/octet-stream` or any non-multipart type), basename via `?filename=report.pdf` or `X-Filename`.
- Multipart (`multipart/form-data`) with a part named `file`.
- Metadata (optional): `X-Attributes` (JSON object) and `X-Attribute-Schema`, validated like the tools' `attributes` / `attribute_schema` before the body is read. A legacy `X-Labels` header (`key:value` items, comma-joined) is translated into the `labels` attribute and merged after any `labels` in `X-Attributes`; only `X-Attributes` is sent upstream, never `X-Labels`. Invalid metadata is a `400` `invalid_input`.

Response `201` with `{"job_id":"…"}`.

```bash
curl -sS -X POST "https://mcp.index4.ai/ingest-upload?filename=report.pdf" -H "x-api-key: $INDEX4AI_API_KEY" -H "Content-Type: application/octet-stream" --data-binary @./report.pdf
```

## Deployment

The image is built and pushed to `ghcr.io/poma-ai/index4ai-mcp:<short-sha>` on pushes to `main` that change image inputs (`.github/workflows/docker-publish.yml`). The container listens on `:8080`: MCP at `/`, health at `GET /health`, protected-resource metadata at `GET /.well-known/oauth-protected-resource`.

| Variable | Default | Description |
|----------|---------|-------------|
| `POMA_API_BASE_URL` | `https://api.index4.ai` | index4.ai API host. Only the origin is used; calls go to `<origin>/v1` on an index4.ai host, `<origin>/index4ai/v1` on any other. Dev: `https://api-dev.index4.ai`. |
| `POMA_STATUS_API_BASE_URL` | API host + `/status/v1` | Job-status SSE service. |
| `POMA_AUTH_SERVER_URL` | derived | OAuth authorization server advertised in the protected-resource metadata. Must be the issuer the api reports, which is the poma-ai.com host of the same environment even on the index4.ai hosts. Unset, it is derived from `POMA_API_BASE_URL` (`api-dev.index4.ai` → `https://api-dev.poma-ai.com`), falling back to `https://api.poma-ai.com`. |
| `POMA_API_JWT_SECRET` | unset | Enables local verification of OAuth bearer JWTs (HMAC-SHA256, `aud`, `exp`, `typ`). Must match the api. Requires `POMA_MCP_RESOURCE`. |
| `POMA_MCP_RESOURCE` | unset | The MCP's public URI, checked against the token `aud`. |
| `POMA_MCP_PUBLIC_URL` | `http://localhost:<port>` | Public base URL used in the metadata and the `WWW-Authenticate` challenge. Required behind the gateway: forwarded headers are not trusted. |
| `POMA_CONSOLE_URL` | `https://console.index4.ai` | Console linked from error messages. Dev: `https://console-dev.index4.ai`. |
| `GRILL_INGEST_MAX_BYTES` | 512 MiB | Max ingest payload; `0` = unlimited. `/ingest-upload` buffers the whole body in memory, so keep this well below the pod memory limit. |
| `GRILL_MCP_MAX_BODY_BYTES` | 16 MiB | Max MCP request body; a smaller `GRILL_INGEST_MAX_BYTES` lowers it. `0` = unlimited. Exceeding it returns a plain-text `413`. |
| `GRILL_TRUSTED_ORIGINS` | unset | Comma-separated origins allowed to make cross-origin state-changing requests. Only browser pages calling the server directly need this; non-browser MCP clients send neither `Sec-Fetch-Site` nor `Origin` and are always allowed. A sibling subdomain counts as cross-origin. |

There is no server-side API key: a request without a token in the header or the `token` argument fails with `missing_token`.

## Development

```bash
go build ./... && go vet ./... && go test ./...
```

## License

MPL-2.0
