package tools

// Signed uploads: the file goes straight from the client to storage through a
// short-lived URL minted by the index4.ai API, and ingestion is then started by
// upload_id (index4ai_ingest, _sync, _batch). The bytes never pass through the
// model context or this server's memory.
//
// Contract: POST /ingest/upload-url and X-Upload-ID on POST /ingest, as specified
// in the API ticket for signed uploads. The signed URL is a credential: it is
// returned to the caller and nowhere else (never logged, never in an error).

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// uploadIDRe bounds an upload_id before it is sent as a header value.
var uploadIDRe = regexp.MustCompile(`^[A-Za-z0-9._~:+/=-]{1,256}$`)

var headerNameRe = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,128}$")

var uploadURLInputSchema = &jsonschema.Schema{
	Type: "object",
	Properties: map[string]*jsonschema.Schema{
		"filename": {
			Type:        "string",
			Description: "Original basename of the file (e.g. report.pdf).",
		},
		"size_bytes": {
			Type:        "integer",
			Description: "Exact size of the file in bytes. The upload is limited to this size.",
		},
		"content_type": {
			Type:        "string",
			Description: "MIME type of the file (e.g. application/pdf). Optional. When given, the upload must send exactly this Content-Type.",
		},
		"token": {
			Type:        "string",
			Description: "index4.ai API key or token. Usually not needed: the server takes the token from the Authorization (Bearer) or x-api-key header in the MCP client config. Only pass explicitly to override.",
		},
		"project_id": projectIDSchema,
	},
	Required: []string{"filename", "size_bytes"},
}

var uploadURLOutputSchema = &jsonschema.Schema{
	Type: "object",
	Properties: map[string]*jsonschema.Schema{
		"upload_id":           {Type: "string", Description: "Pass to index4ai_ingest, index4ai_ingest_sync or an index4ai_ingest_batch item once the file is uploaded."},
		"method":              {Type: "string"},
		"url":                 {Type: "string", Description: "Signed URL. A credential: use it only for the upload and do not repeat it to the user or in logs."},
		"headers":             {Type: "object", AdditionalProperties: &jsonschema.Schema{Type: "string"}, Description: "Headers the upload must send exactly."},
		"expires_at":          {Type: "string"},
		"max_bytes":           {Type: "integer", Description: "Largest file the API accepts."},
		"curl":                {Type: "string", Description: "Ready command; replace <path-to-file> with the local file."},
		"error":               {Type: "string"},
		"code":                errorCodeSchema,
		"retryable":           retryableSchema,
		"retry_after_seconds": retryAfterSchema,
	},
}

var uploadURLTool = &mcp.Tool{
	Name: "index4ai_upload_url",
	Annotations: &mcp.ToolAnnotations{
		// Mints a URL and reserves nothing that costs the caller until ingested;
		// each call returns a new upload_id, so it is not idempotent.
		Title:           "Get Upload URL",
		DestructiveHint: boolPtr(false),
		OpenWorldHint:   boolPtr(true),
	},
	Description:  "Get a short-lived signed URL to upload one large local file straight to index4.ai storage, so its bytes never pass through the model or this server. Steps: (1) call this tool with filename and the exact size_bytes; (2) HTTP PUT the file bytes to `url` with exactly the returned `headers` (the `curl` field is a ready command) before `expires_at`; (3) call index4ai_ingest (or _sync, or an index4ai_ingest_batch item) with the returned `upload_id`. Needs a shell or an HTTP client that can PUT a local file; without one, give the user the file's URL for index4ai_ingest `url` instead. Prefer this over file_base64 for anything beyond a small file. The `url` is a credential: use it only for that PUT and do not show it to the user. `max_bytes` is the largest accepted file. If code is upload_unsupported, signed uploads are not available on this deployment: use `url`, or POST /ingest-upload." + errorHandlingGuidance,
	InputSchema:  uploadURLInputSchema,
	OutputSchema: uploadURLOutputSchema,
}

type UploadURLInput struct {
	Filename    string `json:"filename"`
	SizeBytes   int64  `json:"size_bytes"`
	ContentType string `json:"content_type,omitempty"`
	Token       string `json:"token,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`
}

type UploadURLOutput struct {
	UploadID  string            `json:"upload_id,omitempty"`
	Method    string            `json:"method,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	ExpiresAt string            `json:"expires_at,omitempty"`
	MaxBytes  int64             `json:"max_bytes,omitempty"`
	Curl      string            `json:"curl,omitempty"`
	// GrillError promotes error, code, retryable, retry_after_seconds to the top level.
	GrillError
}

type uploadMint struct {
	UploadID  string            `json:"upload_id"`
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	ExpiresAt string            `json:"expires_at"`
	MaxBytes  int64             `json:"max_bytes"`
}

func UploadURL(ctx context.Context, _ *mcp.CallToolRequest, input UploadURLInput) (*mcp.CallToolResult, UploadURLOutput, error) {
	fail := func(ge GrillError) (*mcp.CallToolResult, UploadURLOutput, error) {
		return errResult(), UploadURLOutput{GrillError: ge}, nil
	}
	token := getToken(ctx, input.Token)
	if token == "" {
		return fail(errOut(CodeMissingToken, "token is required (set an API key as the Authorization: Bearer or x-api-key header in the MCP client config, or pass token)"))
	}
	name := strings.TrimSpace(input.Filename)
	if name != "" {
		name = filepath.Base(name)
	}
	if name == "" || name == "." || name == ".." || name == "/" || name == string(filepath.Separator) || strings.ContainsAny(name, "\r\n\x00") {
		return fail(errOut(CodeInvalidInput, "filename is required (a basename such as report.pdf)"))
	}
	if input.SizeBytes <= 0 {
		return fail(errOut(CodeInvalidInput, "size_bytes is required and must be the exact file size in bytes"))
	}

	// The filename and size are not secrets; the URL in the answer is, and is
	// deliberately absent from every log line below.
	slog.Info("index4ai upload url", "filename", name, "bytes", input.SizeBytes)
	c := grillClient(token)
	body, st, err := grillUploadURL(c, grillUploadURLRequest{Filename: name, SizeBytes: input.SizeBytes, ContentType: strings.TrimSpace(input.ContentType)}, input.ProjectID)
	if err != nil {
		return fail(GrillError{Error: err.Error(), Code: CodeTransportError, Retryable: isRetryableCode(CodeTransportError, 0)})
	}
	const op = "index4.ai upload url"
	if st == http.StatusServiceUnavailable {
		// Not classifyIngestRefusal: its 503 text talks about a document that may already be indexed.
		retry := parseRefusal(body).RetryAfterSeconds
		if retry <= 0 {
			retry = defaultRetryAfter
		}
		return fail(GrillError{Error: fmt.Sprintf("%s: temporarily unavailable (HTTP 503). No upload was reserved. Retry the same call after ~%ds.", op, retry), Code: CodeUpstreamError, Retryable: true, RetryAfterSeconds: retry})
	}
	if msg, code := interpretAuthError(ctx, input.Token, st, body, op); msg != "" {
		return fail(errOut(code, "%s", msg))
	}
	if ge, ok := classifyIngestRefusal(st, body, op); ok {
		return fail(ge)
	}
	if ge, ok := interpretUploadMintRefusal(st, body, op); ok {
		return fail(ge)
	}
	if st != http.StatusOK && st != http.StatusCreated {
		return fail(GrillError{Error: upstreamHTTPMessage(op, st, body), Code: CodeUpstreamError, Retryable: isRetryableCode(CodeUpstreamError, st)})
	}
	var m uploadMint
	if err := json.Unmarshal(body, &m); err != nil {
		return fail(errOut(CodeParseError, "%s: could not parse the response", op))
	}
	if msg := validateUploadMint(&m); msg != "" {
		return fail(errOut(CodeParseError, "%s: %s", op, msg))
	}
	slog.Info("index4ai upload url minted", "upload_id", m.UploadID)
	return nil, UploadURLOutput{
		UploadID: m.UploadID, Method: m.Method, URL: m.URL, Headers: m.Headers,
		ExpiresAt: m.ExpiresAt, MaxBytes: m.MaxBytes, Curl: uploadCurl(&m),
	}, nil
}

// validateUploadMint checks the API answer before it is handed to an agent that
// may put it in a shell command: https URL, PUT, plain header names and values.
// The returned text is fixed and never echoes the response.
func validateUploadMint(m *uploadMint) string {
	if !uploadIDRe.MatchString(m.UploadID) {
		return "response has no usable upload_id"
	}
	if m.Method == "" {
		m.Method = http.MethodPut
	}
	if m.Method != http.MethodPut {
		return "response names an unsupported upload method"
	}
	u, err := url.Parse(m.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "response has no usable https upload URL"
	}
	for k, v := range m.Headers {
		if !headerNameRe.MatchString(k) || strings.ContainsAny(v, "\r\n\x00") {
			return "response has an unusable upload header"
		}
	}
	return ""
}

// uploadCurl builds a ready PUT command. Every server-provided piece is
// single-quoted, so it cannot break out of the command.
func uploadCurl(m *uploadMint) string {
	keys := make([]string, 0, len(m.Headers))
	for k := range m.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("curl -sS --fail -X PUT")
	for _, k := range keys {
		b.WriteString(" -H " + shellQuote(k+": "+m.Headers[k]))
	}
	b.WriteString(" -T <path-to-file> " + shellQuote(m.URL))
	return b.String()
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// refusalReason returns the discriminator of an error body: the migrated
// envelope's `reason`, else the legacy string `code`.
func refusalReason(body []byte) string {
	var e struct {
		Reason string          `json:"reason"`
		Code   json.RawMessage `json:"code"`
	}
	_ = json.Unmarshal(body, &e)
	if e.Reason != "" {
		return e.Reason
	}
	var s string
	if json.Unmarshal(e.Code, &s) == nil {
		return s
	}
	return ""
}

const uploadFallbackHint = "Signed uploads are not available on this deployment: ingest with url (a link the server can fetch) or POST /ingest-upload instead."

// interpretUploadMintRefusal classifies the answers specific to minting an
// upload URL. All messages are fixed text: no upstream text reaches them.
func interpretUploadMintRefusal(status int, body []byte, op string) (GrillError, bool) {
	switch status {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return errOut(CodeUploadUnsupported, "%s: not available (HTTP %d). %s", op, status, uploadFallbackHint), true
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return errOut(CodeInvalidInput, "%s: the request was refused as invalid (HTTP %d, reason: %s). Check filename and size_bytes; size_bytes must not exceed the API's maximum file size.", op, status, publicReason(refusalReason(body))), true
	}
	return GrillError{}, false
}

// interpretUploadClaimRefusal classifies the answers specific to starting an
// ingest from an upload_id. Fixed text only.
func interpretUploadClaimRefusal(status int, body []byte, op string) (GrillError, bool) {
	switch status {
	case http.StatusNotImplemented:
		return errOut(CodeUploadUnsupported, "%s: signed uploads are not available (HTTP 501). %s", op, uploadFallbackHint), true
	case http.StatusNotFound, http.StatusGone:
		return errOut(CodeInvalidInput, "%s: the upload_id is unknown, expired or belongs to another project or account (HTTP %d). Request a new one with index4ai_upload_url and upload the file again.", op, status), true
	case http.StatusConflict:
		switch refusalReason(body) {
		case "upload_incomplete":
			return errOut(CodeUploadIncomplete, "%s: no complete upload was found for this upload_id (HTTP 409, upload_incomplete). The document was NOT ingested. Finish the PUT to the signed URL (re-request one with index4ai_upload_url if it expired), then call ingest again with the same upload_id.", op), true
		case "upload_size_mismatch":
			return errOut(CodeUploadSizeMismatch, "%s: the uploaded file is larger than the size_bytes declared for it (HTTP 409, upload_size_mismatch). The document was NOT ingested. Request a new upload with the exact size_bytes and upload again.", op), true
		}
	}
	return GrillError{}, false
}
