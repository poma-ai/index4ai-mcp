# index4.ai error codes

Every index4.ai tool returns an error envelope alongside its normal output:

```json
{
  "error": "human-readable message",
  "code": "too_many_jobs",
  "retryable": true,
  "retry_after_seconds": 30
}
```

`isError` is `true` on the MCP response. Branch on `code`, never on the text of `error`.

## Retryable

Retry the identical call after `retry_after_seconds` (default to ~30s if absent), except where a row below says otherwise: an ingest 503 can have been accepted, so check the project first.

| Code | Meaning | What to do |
|---|---|---|
| `too_many_jobs` | Account is at its concurrent-job ceiling. The document was **not** ingested. | Wait, retry the same call, and hold off on new ingests until running jobs finish. |
| `fair_use_ingest_stopped` | Ingest is paused by fair use. The document was **not** ingested. This is not job capacity: polling `index4ai_jobs_status` does not help. Search still works. | Tell the user. Retry the same ingest no sooner than `retry_after_seconds` (it can be long: it clears when the fair-use level recovers, at the latest at the next period refill). A job admitted earlier can fail with `429` and `fair use: ingest paused`: re-ingest later. |
| `fair_use_search_throttled` | Search pace of the account's fair-use level exceeded. This is a throttle, not a failure. The tool retries inline only when `retry_after_seconds` is 10 or less; otherwise it returns the throttle at once. | Tell the user it was throttled, wait `retry_after_seconds`, retry the same search. |
| `upload_claim_in_progress` | Another request holds the claim on this `upload_id` and its job is not readable yet. | Retry the same claim after `retry_after_seconds`: it returns the same job and charges once. |
| `transport_error` | Network failure reaching the API. | Retry with backoff. |
| `stream_error` | The status (SSE) stream dropped mid-job. | The job may still be running — prefer `index4ai_ingest_resume` with the known `job_id` over re-uploading. |
| `upstream_error` | An unexpected answer from the index4.ai API: 5xx, or a 429 with an unrecognised reason. An ingest 503 carries `retry_after_seconds`; its outcome is unknown, so check the original project with the same credentials via `index4ai_docs_list` first and use a matching document if there is one (re-ingesting is safe, it dedups, though a dedup hit can still use conversion credits). | `retryable` is authoritative: retry with backoff only when it is true (5xx, unrecognised 429, 503). Any other 4xx `upstream_error` is terminal. |

## Terminal

Do not retry. Fix the cause or abort and tell the user.

| Code | Meaning | What to do |
|---|---|---|
| `missing_token` | No credential on the request. | Authorize the server (OAuth via the client's MCP settings), set an `x-api-key` / `Authorization: Bearer` header in the MCP client config, or pass `token` on the call. |
| `auth_expired` | Credential rejected or expired. | Re-authenticate, or generate a new key in the index4.ai console (the URL is in the error message). Say explicitly which key was rejected and which one is needed. |
| `payment_required` | Credits are exhausted or the payer's subscription ended (HTTP 402, `quota_exceeded`), or an unrecognised billing refusal: read the message. | Check the payer's subscription first and renew it if it ended. Add credits only if an active plan uses credits and the balance is exhausted. The console URL is in the error message. |
| `storage_cap_exceeded` | The plan's storage or file allowance is reached, or no subscription covers the project (HTTP 402). Credits do not help. | Delete documents you no longer need, move to a larger plan, or subscribe if no subscription covers the project. |
| `orga_subscription_required` | The organisation that owns the project has no subscription of its own (HTTP 402). Credits do not help. | An organisation admin needs to subscribe the organisation. |
| `forbidden` | Credential is valid but not authorized for this project or action. | Check the project with `index4ai_projects`; the key may be scoped to a different one. |
| `project_protected` | The target project blocks this operation. | Choose another project or lift the protection in the console. |
| `invalid_input` | Bad arguments — e.g. zero or several of `file_base64`/`url`/`upload_id`, a signed-upload problem (unknown or expired `upload_id`, `upload_incomplete`: the PUT did not happen, a file over the size limit, a zip, too many unclaimed uploads), a payload over `GRILL_INGEST_MAX_BYTES`, or a `project_id` that differs from the project the project API key is bound to (API `409 project_id_conflict`). | Fix the arguments. Never retry unchanged. |
| `upload_unsupported` | Signed uploads are not available on this deployment (HTTP 501). | Use `file_base64`, `url` or `POST /ingest-upload`. |
| `parse_error` | The API response could not be decoded. | Report it; likely a server-side or version-skew bug. |
| `job_failed` | Ingestion ran and failed — usually an unsupported or corrupt file. | Report the message to the user. Re-uploading the same bytes will fail the same way. |

An MCP request body over the server's limit (16 MiB by default, about 12 MiB of file as
base64) is refused by the transport with a plain-text HTTP `413`, not this envelope. Use
`url` or `POST /ingest-upload` for files that size.
