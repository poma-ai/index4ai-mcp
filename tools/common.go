package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/poma-ai/poma-cli/pkg/client"
)

const (
	defaultAPIBaseURL = "https://api.index4.ai"
	defaultConsoleURL = "https://console.index4.ai"
	// defaultVersionPrefix is the version path on the index4.ai hosts, whose gateway
	// rewrites /v1/* to /index4ai/v1/*. mountedVersionPrefix is the path the API itself
	// serves, used on any other host (api.poma-ai.com, a local api, test stubs), where
	// /v1 is the retired POMA API v1 and answers 410.
	defaultVersionPrefix = "/v1"
	mountedVersionPrefix = "/index4ai/v1"
	index4aiDomain       = "index4.ai"
	defaultStatusPrefix  = "/status/v1"
)

// apiOrigin is the scheme://host of the index4.ai API: POMA_API_BASE_URL with any path
// dropped, so "https://api.index4.ai", ".../v1" and ".../index4ai/v1" all work.
func apiOrigin() string {
	v := strings.TrimRight(strings.TrimSpace(os.Getenv("POMA_API_BASE_URL")), "/")
	if v == "" {
		return defaultAPIBaseURL
	}
	if u, err := url.Parse(v); err == nil && u.Scheme != "" && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return v
}

// apiBaseURL is the versioned index4.ai API root: <origin>/v1 on an index4.ai host,
// <origin>/index4ai/v1 anywhere else. Any path on POMA_API_BASE_URL is replaced rather
// than kept: a grill-era value such as https://api.poma-ai.com/v3 would otherwise send
// every call to /v3/ingest, which does not exist (v3 serves /v3/grill/ingest).
func apiBaseURL() string {
	origin := apiOrigin()
	if u, err := url.Parse(origin); err == nil {
		if h := u.Hostname(); h == index4aiDomain || strings.HasSuffix(h, "."+index4aiDomain) {
			return origin + defaultVersionPrefix
		}
	}
	return origin + mountedVersionPrefix
}

// consoleURL is the web console that user-facing messages send people to (API keys,
// usage, project settings). POMA_CONSOLE_URL overrides it (console-dev.index4.ai on dev).
func consoleURL() string {
	if v := strings.TrimSpace(os.Getenv("POMA_CONSOLE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultConsoleURL
}

// statusVersionSuffixRE matches a POMA_STATUS_API_BASE_URL that already names a version.
var statusVersionSuffixRE = regexp.MustCompile(`/v[0-9]+$`)

// statusAPIBaseURL is the job-status SSE service. It is not under the API version: the
// gateway serves it at /status/v1 on the API host, so it hangs off apiOrigin.
func statusAPIBaseURL() string {
	if v := strings.TrimRight(os.Getenv("POMA_STATUS_API_BASE_URL"), "/"); v != "" {
		if statusVersionSuffixRE.MatchString(v) {
			return v
		}
		return v + defaultStatusPrefix
	}
	return apiOrigin() + defaultStatusPrefix
}

// errResult returns a CallToolResult with IsError set, to be returned together with an
// output value carrying the GrillError fields. go-sdk v1.9.0+ does not marshal that output
// for an IsError result (neither StructuredContent nor the text fallback), so addTool in
// tools.go fills Content with the output JSON. IsError: true signals a tool-level error to
// spec-compliant MCP clients.
func errResult() *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true}
}

// Stable machine-readable error codes emitted alongside the human-readable
// error string on every grill tool error. Clients branch on these (and on
// Retryable), never on the prose message. See GrillError.
const (
	CodeMissingToken     = "missing_token"
	CodeInvalidInput     = "invalid_input"
	CodeAuthExpired      = "auth_expired"
	CodePaymentRequired  = "payment_required"
	CodeProjectProtected = "project_protected"
	CodeForbidden        = "forbidden"
	CodeTooManyJobs      = "too_many_jobs"
	// Reason-specific refusals. Each is a distinct remedy, so each gets its own
	// code (payment_required stays the credits-exhausted code).
	CodeStorageCapExceeded       = "storage_cap_exceeded"
	CodeOrgaSubscriptionRequired = "orga_subscription_required"
	CodeFairUseIngestStopped     = "fair_use_ingest_stopped"
	CodeFairUseSearchThrottled   = "fair_use_search_throttled"
	CodeUpstreamError            = "upstream_error"
	CodeTransportError           = "transport_error"
	CodeParseError               = "parse_error"
	CodeJobFailed                = "job_failed"
	CodeStreamError              = "stream_error"
	// Signed uploads. upload_claim_in_progress is transient (another request holds the claim);
	// upload_unsupported means the deployment does not sign uploads.
	CodeUploadClaimInProgress = "upload_claim_in_progress"
	CodeUploadUnsupported     = "upload_unsupported"
)

// GrillError is the shared, embeddable error envelope for every grill tool
// output. It is embedded anonymously into each output struct so its fields are
// promoted to the top level of the JSON output: the `error` key is byte-for-byte
// unchanged from before this envelope existed, and `code`/`retryable`/
// `retry_after_seconds` are purely additive (all omitempty). A machine-readable
// Code accompanies every error so clients can branch on it instead of
// string-matching the prose Error. Retryable is true only for transient codes
// (too_many_jobs, fair_use_ingest_stopped, fair_use_search_throttled,
// transport_error, stream_error, and upstream_error for a 5xx or a 429).
type GrillError struct {
	Error             string `json:"error,omitempty"`
	Code              string `json:"code,omitempty"`
	Retryable         bool   `json:"retryable,omitempty"`
	RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
}

// errOut builds a GrillError with a code and a formatted message. Retryable is
// left false; call sites that need it set it from isRetryableCode.
func errOut(code, format string, args ...any) GrillError {
	return GrillError{Error: fmt.Sprintf(format, args...), Code: code}
}

// isRetryableCode is the single source of truth for the taxonomy's retry
// contract: true only for too_many_jobs, the fair_use_* codes, transport_error,
// stream_error, and upstream_error when httpStatus is 5xx or 429 (an
// unrecognised 429 reason). Pass httpStatus 0 for codes that
// don't depend on it. Every call site that sets GrillError.Retryable derives
// it from this function so the contract can't drift out of sync per-site.
func isRetryableCode(code string, httpStatus int) bool {
	switch code {
	case CodeTooManyJobs, CodeTransportError, CodeStreamError, CodeFairUseIngestStopped, CodeFairUseSearchThrottled, CodeUploadClaimInProgress:
		return true
	case CodeUpstreamError:
		return httpStatus >= 500 || httpStatus == http.StatusTooManyRequests
	default:
		return false
	}
}

func guessExtensionFromContent(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	ct := http.DetectContentType(data)
	exts, err := mime.ExtensionsByType(ct)
	if err != nil || len(exts) == 0 {
		return ""
	}
	return exts[0]
}

// contextKeyAPIToken is the context key for a per-request API token injected by HTTP middleware.
type contextKeyAPIToken struct{}

// WithAPIToken returns a context carrying the given API token.
func WithAPIToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, contextKeyAPIToken{}, token)
}

// testClientHook is nil in production. Tests set it (tools TestMain) to adjust
// every API client grillClient builds — there, to refuse any dial that is not
// to a loopback stub, so no test can reach a live API.
var testClientHook func(*client.Client)

// grillClient builds the API client for one tool call; see apiTransport for the
// origin and trace headers it adds. The test hook runs before the wrapper
// because it type-asserts the base *http.Transport.
func grillClient(token string) *client.Client {
	c := client.New(apiBaseURL(), token)
	if testClientHook != nil {
		testClientHook(c)
	}
	c.HTTP.Transport = withAPITransport(c.HTTP.Transport)
	return c
}

// projectKeyPrefix is the wire prefix of project-bound API keys
// (e.g. poma_proj_gr_…). Account keys are poma_acc_…; login JWTs have no prefix.
const projectKeyPrefix = "poma_proj_"

// sourceProjectKey is the scope.source value when the project is selected by
// the project API key itself rather than by an argument or env var.
const sourceProjectKey = "project API key"

// isProjectKey reports whether token is a project-bound API key. Such a key
// selects exactly one project on the gateway: /projects (listing) refuses it
// with 403, /projects/info returns the bound project, and a divergent
// X-Project-ID is rejected with 409 project_id_conflict.
func isProjectKey(token string) bool {
	return strings.HasPrefix(token, projectKeyPrefix)
}

// projectIDSource resolves the project ID and reports where it came from, for
// the human-readable scope hint. A project API key with no explicit selection
// reports sourceProjectKey and an empty id: the gateway binds the project from
// the key, so the server never needs to know the id up front.
func projectIDSource(token, inputProjectID string) (id, source string) {
	if inputProjectID != "" {
		return inputProjectID, "project_id argument"
	}
	if isProjectKey(token) {
		return "", sourceProjectKey
	}
	return "", "account default (no project_id set)"
}

// interpretProjectConflict recognises the gateway's 409 project_id_conflict:
// the request carried an X-Project-ID (from the project_id argument) that differs from the project the presented project API key
// is bound to. The key always wins on the gateway, so the request is
// ambiguous and rejected. This is a configuration error on the caller's side,
// classified invalid_input (terminal), never a transient upstream_error.
func interpretProjectConflict(statusCode int, body []byte, operation string) (msg string, ok bool) {
	if statusCode != http.StatusConflict {
		return "", false
	}
	var errResp struct {
		Code   json.RawMessage `json:"code"`
		Reason string          `json:"reason"`
	}
	_ = json.Unmarshal(body, &errResp)
	code := strings.Trim(string(errResp.Code), `"`)
	if errResp.Reason != "project_id_conflict" && code != "project_id_conflict" {
		return "", false
	}
	return fmt.Sprintf(
		"%s: project_id conflict (HTTP 409). The project_id argument names a different project "+
			"than the one the project API key is bound to. A project key selects its project by itself: drop the project_id, "+
			"or use an account API key to address other projects.",
		operation,
	), true
}

// getToken resolves the API token with this priority:
//  1. Explicit tool argument
//  2. Per-request token injected by HTTP middleware (x-api-key / Authorization header)
//
// There is deliberately no server-side fallback key: this is a hosted, multi-tenant
// server, and a fallback would hand the operator's key to every unauthenticated caller.
func getToken(ctx context.Context, inputToken string) string {
	if inputToken != "" {
		return inputToken
	}
	if v, ok := ctx.Value(contextKeyAPIToken{}).(string); ok && v != "" {
		return v
	}
	return ""
}

// tokenSource describes which credential was used, for error messages.
func tokenSource(ctx context.Context, inputToken string) string {
	if inputToken != "" {
		return "per-call token argument"
	}
	if v, ok := ctx.Value(contextKeyAPIToken{}).(string); ok && v != "" {
		return "x-api-key / Authorization header"
	}
	return "unknown"
}

// interpretAuthError returns a user-friendly error string and a stable error
// code for 401/402/403 responses. Returns ("", "") if the status code is not an
// auth/billing error (including capacity/quota 403s, which are handled by
// interpretTooManyJobs).
func interpretAuthError(ctx context.Context, inputToken string, statusCode int, body []byte, operation string) (msg, code string) {
	if statusCode != http.StatusUnauthorized && statusCode != http.StatusPaymentRequired && statusCode != http.StatusForbidden {
		return "", ""
	}

	src := tokenSource(ctx, inputToken)

	if statusCode == http.StatusPaymentRequired {
		return interpretPaymentRequired(src, body, operation)
	}

	if statusCode == http.StatusUnauthorized {
		return fmt.Sprintf(
			"%s: authentication failed (HTTP 401). The token provided via %s is invalid, expired, or malformed. "+
				"Generate a valid API key at %s and set it as the Authorization (Bearer) or x-api-key header in your MCP client config, or pass it as the token argument.",
			operation, src, consoleURL(),
		), CodeAuthExpired
	}

	// 403 — try to parse the JSON error envelope for a specific message.
	//
	// Two wire shapes: the migrated envelope carries a snake_case `reason`
	// discriminator (and `code` becomes the numeric HTTP status), while the
	// legacy envelope carries the discriminator as the string `code`. Switch on
	// `reason` when present and never fall through to the code-string switch —
	// the numeric code deserializes to "403" and matches no token. Only the
	// pre-migration server (empty `reason`) uses the legacy string `code`.
	var errResp struct {
		Code   json.RawMessage `json:"code"`
		Reason string          `json:"reason"`
	}
	if json.Unmarshal(body, &errResp) == nil {
		code := strings.Trim(string(errResp.Code), `"`)
		projectProtectedMsg := fmt.Sprintf(
			"%s: this project is protected (HTTP 403). The token provided via %s is an account-level key, "+
				"but this project requires a project API key. Generate one at %s in the project settings, "+
				"or set the project to unprotected.",
			operation, src, consoleURL(),
		)
		forbiddenMsg := fmt.Sprintf(
			"%s: access denied (HTTP 403). The token provided via %s does not have access to this project — "+
				"you may not own it or aren't a member of the organization. "+
				"Use index4ai_projects to list projects accessible with your current key.",
			operation, src,
		)
		if errResp.Reason != "" {
			switch errResp.Reason {
			case "too_many_jobs", "quota_exceeded":
				// Not an auth error — this is a capacity/quota limit.
				return "", ""
			case "project_protected":
				return projectProtectedMsg, CodeProjectProtected
			case "forbidden":
				return forbiddenMsg, CodeForbidden
			}
		} else {
			switch code {
			case "too_many_jobs", "quota_exceeded":
				// Not an auth error — this is a capacity/quota limit.
				return "", ""
			case "project_protected":
				return projectProtectedMsg, CodeProjectProtected
			case "forbidden":
				return forbiddenMsg, CodeForbidden
			}
		}
	}

	// Legacy: plain-text "too many jobs" from older API versions.
	bodyStr := strings.TrimSpace(string(body))
	if bodyStr == "too many jobs" || bodyStr == "quota exceeded" {
		return "", ""
	}

	// An unrecognised 403 body (a gateway or WAF page, plaintext) is never echoed: only the JSON
	// error/message field, bounded and cleaned, as upstreamHTTPMessage does.
	text := fmt.Sprintf("%s: forbidden (HTTP 403). The token provided via %s was rejected.", operation, src)
	if detail := upstreamDetail(body); detail != "" {
		text += " Server: " + detail
	}
	return text, CodeForbidden
}

// interpretTooManyJobs recognises the job-capacity backpressure signal and, when
// present, returns an explicit throttle instruction plus the suggested retry
// delay in seconds. ok is false for any other response.
//
// The signal is HTTP 429 with code "too_many_jobs" (current API), a legacy 403
// carrying the same code, or the legacy plaintext body "too many jobs". The API
// also sets a Retry-After header, but the JSON body's retry_after_seconds
// carries the same hint and is what we can read here without header access.
//
// The message instructs the calling agent: the ingest did NOT happen,
// the refusal is transient (retry the same ingest after the delay),
// and it must stop sending new
// ingests until capacity frees. This tool result is the only backpressure
// channel an LLM client sees, so it has to be an imperative instruction, not a
// terse error.
func interpretTooManyJobs(statusCode int, body []byte) (msg string, retryAfter int, ok bool) {
	// code is numeric (429) on the current API and a string ("too_many_jobs") on
	// legacy 403 responses — RawMessage accepts either without a decode error.
	var errResp struct {
		Code              json.RawMessage `json:"code"`
		Reason            string          `json:"reason"`
		Error             string          `json:"error"`
		Message           string          `json:"message"`
		RetryAfterSeconds int             `json:"retry_after_seconds"`
	}
	_ = json.Unmarshal(body, &errResp)
	code := strings.Trim(string(errResp.Code), `"`)

	// A 429 whose reason names something else (fair use, or a reason added
	// later) is not job capacity; interpretFairUse and
	// interpretUnknownTooManyRequests handle it.
	if statusCode == http.StatusTooManyRequests && errResp.Reason != "" && errResp.Reason != "too_many_jobs" {
		return "", 0, false
	}
	isCapacity := statusCode == http.StatusTooManyRequests ||
		errResp.Reason == "too_many_jobs" ||
		code == "too_many_jobs" ||
		strings.TrimSpace(string(body)) == "too many jobs"
	if !isCapacity {
		return "", 0, false
	}

	retryAfter = errResp.RetryAfterSeconds
	if retryAfter <= 0 {
		retryAfter = 5
	}

	// The migrated envelope renames the human field message→error; read error
	// first so the LLM detail stays populated across the rename, falling back to
	// the legacy message. A body that carries neither (a proxy page, plaintext)
	// is not echoed.
	detail := errResp.Error
	if detail == "" {
		detail = errResp.Message
	}
	detail = sanitizeEcho(detail)
	server := ""
	if detail != "" {
		server = " Server: " + detail
	}

	msg = fmt.Sprintf(
		"index4.ai ingest: job queue full: the account is at its concurrent-job capacity (too_many_jobs). "+
			"This is a TRANSIENT backpressure signal, NOT a failure: the document was NOT ingested and no credits were spent. "+
			"Wait ~%ds, then retry this same ingest. Do NOT send more ingests until capacity frees — "+
			"poll index4ai_jobs_status and resume only once active jobs drop below the account limit.%s",
		retryAfter, server,
	)
	return msg, retryAfter, true
}

// refusalEnvelope is the JSON shape shared by the 402/429/503 refusals. The
// reason field is the discriminator; the status code alone is never enough
// because one status carries several different remedies.
type refusalEnvelope struct {
	Reason            string `json:"reason"`
	Error             string `json:"error"`
	OrgaID            string `json:"orga_id"`
	RetryAfterSeconds int    `json:"retry_after_seconds"`
}

func parseRefusal(body []byte) refusalEnvelope {
	var e refusalEnvelope
	_ = json.Unmarshal(body, &e)
	return e
}

// interpretPaymentRequired maps a 402 to a message and code by reason. Only
// quota_exceeded means "credits are exhausted"; the others have different
// remedies. An unknown or missing reason gets a generic message that shows the
// reason, so a new API reason is visible rather than mislabelled.
func interpretPaymentRequired(src string, body []byte, operation string) (msg, code string) {
	e := parseRefusal(body)
	if e.Reason == "" && legacyQuotaExceeded(body) {
		e.Reason = "quota_exceeded"
	}
	switch e.Reason {
	case "quota_exceeded":
		return fmt.Sprintf(
			"%s: credits exhausted or subscription ended (HTTP 402, quota_exceeded). The payer of this project (the account behind the token provided via %s, or the organisation that owns the project) "+
				"has no credits left, or its subscription has ended. Check the payer's subscription at %s first and renew it if it ended; add credits only if an active plan uses credits and the balance is exhausted.",
			operation, src, consoleURL(),
		), CodePaymentRequired
	case "storage_cap_exceeded":
		return fmt.Sprintf(
			"%s: storage or file allowance reached (HTTP 402, storage_cap_exceeded). The plan covering this project cannot hold more documents or pages "+
				"(this also applies when no subscription covers the project). Adding credits does not help. "+
				"Delete documents you no longer need, move to a larger plan, or, if no subscription covers the project, subscribe, at %s.",
			operation, consoleURL(),
		), CodeStorageCapExceeded
	case "orga_subscription_required":
		who := "The organisation that owns this project"
		if orgaIDRe.MatchString(e.OrgaID) {
			who += " (orga_id " + e.OrgaID + ")"
		}
		return fmt.Sprintf(
			"%s: organisation subscription required (HTTP 402, orga_subscription_required). %s has no active subscription of its own. "+
				"Buying credits does not help. An organisation admin needs to subscribe the organisation at %s.",
			operation, who, consoleURL(),
		), CodeOrgaSubscriptionRequired
	}
	reason := publicReason(e.Reason)
	return fmt.Sprintf(
		"%s: payment required (HTTP 402, reason: %s). The request was refused for billing reasons. Check usage and plan at %s.",
		operation, reason, consoleURL(),
	), CodePaymentRequired
}

// Search throttling is retried inside the tool, bounded, so a brief throttle
// never surfaces as a failure.
const (
	searchThrottleRetries = 2
	searchThrottleMaxWait = 10 * time.Second
	defaultRetryAfter     = 5
)

// throttleSleep waits d or until ctx ends. A variable so tests do not sleep.
var throttleSleep = func(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// interpretFairUse recognises a 429 whose reason is a fair-use refusal and
// returns the classified error. ok is false for any other response, including
// a 429 with another reason.
func interpretFairUse(statusCode int, body []byte, operation string) (GrillError, bool) {
	if statusCode != http.StatusTooManyRequests {
		return GrillError{}, false
	}
	e := parseRefusal(body)
	retry := e.RetryAfterSeconds
	if retry <= 0 {
		retry = defaultRetryAfter
	}
	switch e.Reason {
	case "fair_use_ingest_stopped":
		return GrillError{
			Error: fmt.Sprintf(
				"%s: ingest paused by fair use (HTTP 429, fair_use_ingest_stopped). The document was NOT ingested. "+
					"This is not a job-capacity problem: polling index4ai_jobs_status does not help. "+
					"Ingest resumes when the account's fair-use level recovers, at the latest when the plan's period refills. "+
					"Tell the user, do not retry in a loop, and retry the same ingest no sooner than ~%ds. Searching still works.",
				operation, retry),
			Code: CodeFairUseIngestStopped, Retryable: isRetryableCode(CodeFairUseIngestStopped, 0), RetryAfterSeconds: retry,
		}, true
	case "fair_use_search_throttled":
		return GrillError{
			Error: fmt.Sprintf(
				"%s: search throttled by fair use (HTTP 429, fair_use_search_throttled). The search did NOT fail permanently: "+
					"the account exceeded the search pace of its fair-use level. Tell the user it was throttled, wait ~%ds, then retry the same search.",
				operation, retry),
			Code: CodeFairUseSearchThrottled, Retryable: isRetryableCode(CodeFairUseSearchThrottled, 0), RetryAfterSeconds: retry,
		}, true
	}
	return GrillError{}, false
}

// interpretUnknownTooManyRequests covers a 429 with a reason this server does
// not know: generic, shows the reason, retryable with the server's hint.
func interpretUnknownTooManyRequests(statusCode int, body []byte, operation string) (GrillError, bool) {
	if statusCode != http.StatusTooManyRequests {
		return GrillError{}, false
	}
	e := parseRefusal(body)
	retry := e.RetryAfterSeconds
	if retry <= 0 {
		retry = defaultRetryAfter
	}
	reason := publicReason(e.Reason)
	return GrillError{
		Error: fmt.Sprintf("%s: too many requests (HTTP 429, reason: %s). Wait ~%ds, then retry.",
			operation, reason, retry),
		Code: CodeUpstreamError, Retryable: isRetryableCode(CodeUpstreamError, http.StatusTooManyRequests), RetryAfterSeconds: retry,
	}, true
}

// ingestUnavailable maps a 503 on ingest to a retriable error. The body does
// not prove which layer answered (the API fails an ingest closed with Retry-After
// 5 when it cannot read its fair-use state, but a proxy answers 503 too), so the
// message claims only what is known: the request was not accepted or its
// outcome is unknown.
func ingestUnavailable(statusCode int, body []byte, operation string) (GrillError, bool) {
	if statusCode != http.StatusServiceUnavailable {
		return GrillError{}, false
	}
	e := parseRefusal(body)
	retry := e.RetryAfterSeconds
	if retry <= 0 {
		retry = defaultRetryAfter
	}
	if e.Reason == "orga_access_unavailable" {
		// The API refused before changing anything: nothing was ingested.
		return GrillError{
			Error: fmt.Sprintf("%s: organisation access could not be checked (HTTP 503, orga_access_unavailable). The request was refused without changing anything: the document was NOT ingested. Retry the same call after ~%ds.",
				operation, retry),
			Code: CodeUpstreamError, Retryable: isRetryableCode(CodeUpstreamError, http.StatusServiceUnavailable), RetryAfterSeconds: retry,
		}, true
	}
	return GrillError{
		Error: fmt.Sprintf("%s: temporarily unavailable (HTTP 503). The request was not accepted or its outcome is unknown. This is transient: "+
			"the document may already be indexed if the response was lost after acceptance. Check the ORIGINAL project with the same credentials via index4ai_docs_list (a refused ingest has no job_id); if you can confirm a matching document there, use it and do not ingest again. Only if it is absent, or you cannot tell, retry after the full ~%ds. Re-ingesting is safe because identical content is deduplicated, but a dedup hit can still use conversion credits.",
			operation, retry),
		Code: CodeUpstreamError, Retryable: isRetryableCode(CodeUpstreamError, http.StatusServiceUnavailable), RetryAfterSeconds: retry,
	}, true
}

// classifyIngestRefusal is the one place that turns a non-success ingest
// answer into a classified error, shared by the MCP tools and /ingest-upload.
// Order matters: fair-use reasons before the job-capacity check (which treats a
// reasonless 429 as capacity), the unknown-reason 429 after it.
func classifyIngestRefusal(status int, body []byte, operation string) (GrillError, bool) {
	if ge, ok := interpretFairUse(status, body, operation); ok {
		return ge, true
	}
	if msg, retryAfter, ok := interpretTooManyJobs(status, body); ok {
		return GrillError{Error: msg, Code: CodeTooManyJobs, Retryable: isRetryableCode(CodeTooManyJobs, 0), RetryAfterSeconds: retryAfter}, true
	}
	if ge, ok := interpretUnknownTooManyRequests(status, body, operation); ok {
		return ge, true
	}
	return ingestUnavailable(status, body, operation)
}

var orgaIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

var reasonRe = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// publicReason returns the reason only when it is a plain identifier, else
// "none given", so no upstream text reaches the message.
func publicReason(r string) string {
	if reasonRe.MatchString(r) {
		return r
	}
	return "none given"
}

const fairUseMarker = "fair use: ingest paused"

// jobFairUsePaused reports whether a job status says the job was stopped by the
// fair-use ingest pause. The text may sit in `error` or in `detail`.
func jobFairUsePaused(s *jobStatusFull) bool {
	return s.detailFairUse || strings.Contains(strings.ToLower(s.Error), fairUseMarker)
}

const fairUseJobHint = " (ingest is paused by fair use, not a job-capacity problem: tell the user and submit a fresh ingest after the pause clears; polling again only re-reads this failed job)"

// jobFailureMessage builds the job_failed text for a failed job status. The
// `error` field is echoed as before. `detail` is used only to detect the
// fair-use pause: its text is never included, so an upstream body in it (a
// proxy page naming an internal host) cannot reach the output.
func jobFailureMessage(s *jobStatusFull) string {
	paused := jobFairUsePaused(s)
	msg := "job failed"
	switch {
	case s.Error != "":
		msg += ": " + s.Error
	case paused:
		msg += ": fair use: ingest paused"
	}
	if paused {
		msg += fairUseJobHint
	}
	return msg
}

const echoMax = 200

// sanitizeEcho strips control characters and bounds a server-provided text.
func sanitizeEcho(text string) string {
	text = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(text))
	if r := []rune(text); len(r) > echoMax {
		text = string(r[:echoMax]) + "..."
	}
	return text
}

// upstreamHTTPMessage is the text of a generic non-success answer: the status
// plus the body's own `error` (or `message`) field when the body is JSON that
// carries one, bounded and cleaned. A body that is not such JSON (a proxy page,
// plaintext) is never echoed.
func upstreamHTTPMessage(operation string, status int, body []byte) string {
	if detail := upstreamDetail(body); detail != "" {
		return fmt.Sprintf("%s: HTTP %d: %s", operation, status, detail)
	}
	return fmt.Sprintf("%s: HTTP %d", operation, status)
}

// upstreamDetail is the body's own `error` (or `message`) field when the body is JSON that carries
// one, bounded and cleaned. A body that is not such JSON (a proxy page, plaintext) yields "".
func upstreamDetail(body []byte) string {
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &e)
	detail := e.Error
	if detail == "" {
		detail = e.Message
	}
	return sanitizeEcho(detail)
}

// legacyQuotaExceeded recognises the pre-reason shapes of a credit shortfall: a
// string code "quota_exceeded" or the plaintext body "quota exceeded".
func legacyQuotaExceeded(body []byte) bool {
	var c struct {
		Code json.RawMessage `json:"code"`
	}
	if json.Unmarshal(body, &c) == nil && strings.Trim(string(c.Code), `"`) == "quota_exceeded" {
		return true
	}
	return strings.TrimSpace(string(body)) == "quota exceeded"
}
