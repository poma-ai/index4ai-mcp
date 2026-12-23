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

The server is hosted only, so it cannot read files on your machine.

## What the skills send and run

Everything the skills send goes to index4.ai:

- Documents you add, and only the files, folders and URLs you name: a small file as
  `file_base64`, or a remote document as its `url`, which index4.ai fetches. The file name
  and any attributes you set go with them.
- Search questions and filters, plus the document, job and project ids a request needs.

Requests carry your index4.ai credential.

A large local file is uploaded by the agent with one `curl` command, to a short-lived
`https` address for index4.ai storage that `index4ai_ingest_upload_url` returns. Its name,
size and type are sent first, to get that address. If that is not possible, the file goes
by `POST` to `https://mcp.index4.ai/ingest-upload` or `https://api.index4.ai` with your API
key: the agent runs that only if a key is available to it, and otherwise gives you the
command to run.

On your machine the skills only read the files you name, including their size, and run one
of the uploads above. They save no files: search results and document lists come back from
index4.ai through the tools.

## Tools the plugin exposes

| Tool | What it does |
|---|---|
| `index4ai_explain` | How index4.ai works, and how to get an API key. No auth. |
| `index4ai_ingest` | Start an ingest, return `job_id` immediately. |
| `index4ai_ingest_sync` | Ingest and wait for a terminal state. |
| `index4ai_ingest_upload_url` | Signed upload URL for a large local file; claim it with `upload_id` on an ingest tool. |
| `index4ai_ingest_batch` | Ingest up to 50 documents in one call; one `job_id` or error per item. |
| `index4ai_ingest_resume` | Reattach to a running job's status stream. |
| `index4ai_jobs_status` | Status snapshots for up to 50 jobs. |
| `index4ai_search` | Hybrid search returning concatenated RAG context. |
| `index4ai_docs_list` | Documents in the project, with ids and metadata. |
| `index4ai_attributes` | Typed attribute names and types already declared in the project; call before passing `attributes` to an ingest tool, and reuse a listed name where one fits. |
| `index4ai_projects` | Projects reachable by the credential, and the default. |

## Versioning

`plugin.json` tracks the tool surface it documents (currently `0.4.2`). When the tools in
`tools/` change, update the skills and bump `version` in `plugin.json` and in
`.claude-plugin/plugin.json`. The marketplace entry carries no version on purpose: Claude
Code takes it from `.claude-plugin/plugin.json`, and installed users only receive an update
when that value changes.

## License

MPL-2.0
