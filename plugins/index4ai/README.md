# index4.ai agent plugin

An [Agent Plugin](https://agent-plugins.org) (spec 1.0.0) that gives any supporting agent
the index4.ai context engine: ingest documents, then search them semantically.

## Install

In a Claude Code session (2.1.275 or later), one step adds the marketplace and installs:

```
/plugin install index4ai --marketplace poma-ai/index4ai-mcp
```

From a shell, `claude plugin install index4ai --marketplace poma-ai/index4ai-mcp` does the
same on 2.1.292 or later; on older versions run
`claude plugin marketplace add poma-ai/index4ai-mcp` and then
`claude plugin install index4ai@index4ai`. The marketplace is served by
`.claude-plugin/marketplace.json` at the repo root.

For Cursor, Codex and other clients, `npx plugins add https://github.com/poma-ai/index4ai-mcp`
installs into whichever tools it detects. Per-client steps are in [MANUAL.md](MANUAL.md).

## MCP server

`mcp.json` points at the hosted endpoint, so there is nothing to install:

```json
{
  "index4ai": {
    "type": "streamable-http",
    "url": "https://mcp.index4.ai"
  }
}
```

Auth is OAuth 2.0. The first connection returns `401` with a `WWW-Authenticate` challenge
and the client walks you through a browser login. MCP SDKs handle registration, token
exchange, and refresh automatically.

Prefer an API key over OAuth? Add headers:

```json
{
  "index4ai": {
    "type": "streamable-http",
    "url": "https://mcp.index4.ai",
    "headers": { "x-api-key": "your-api-key" }
  }
}
```

The server is hosted only, so it cannot read files on your machine. Ingest remote
documents by `url` and small ones by `file_base64`; large local files are uploaded straight to
storage with `index4ai_upload_url` and ingested by `upload_id`, or go through
`POST https://mcp.index4.ai/ingest-upload` (see the ingest skill).

## Tools the plugin exposes

| Tool | What it does |
|---|---|
| `index4ai_explain` | How index4.ai works, and how to get an API key. No auth. |
| `index4ai_ingest` | Start an ingest, return `job_id` immediately. |
| `index4ai_ingest_sync` | Ingest and wait for a terminal state. |
| `index4ai_upload_url` | Signed URL to upload one large local file straight to storage; ingest it afterwards with `upload_id`. |
| `index4ai_ingest_batch` | Ingest up to 50 documents in one call; one `job_id` or error per item. |
| `index4ai_ingest_resume` | Reattach to a running job's status stream. |
| `index4ai_jobs_status` | Status snapshots for up to 50 jobs. |
| `index4ai_search` | Hybrid search returning concatenated RAG context. |
| `index4ai_docs_list` | Documents in the project, with ids and metadata. |
| `index4ai_attributes` | Typed attribute names and types already declared in the project; call before passing `attributes` to an ingest tool, and reuse a listed name where one fits. |
| `index4ai_projects` | Projects reachable by the credential, and the default. |

## Versioning

`plugin.json` tracks the tool surface it documents (currently `0.4.0`). When the tools in
`tools/` change, update the skills and bump `version` in `plugin.json` and in
`.claude-plugin/plugin.json`. The marketplace entry carries no version on purpose: Claude
Code takes it from `.claude-plugin/plugin.json`, and installed users only receive an update
when that value changes.

## License

MPL-2.0
