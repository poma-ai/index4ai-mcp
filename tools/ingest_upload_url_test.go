package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const testUploadID = "0f8fad5b-d9cb-469f-a165-70867728950e"

// uploadStub answers the index4.ai API paths used by signed uploads.
type uploadStub struct {
	mintBody    map[string]any
	mintHeaders http.Header
	claimHeader http.Header
	claimBody   string
	claimStatus int
	claimAnswer string
	mintStatus  int
	mintAnswer  string
}

func (u *uploadStub) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index4ai/v1/ingest/upload-url":
			u.mintHeaders = r.Header.Clone()
			_ = json.NewDecoder(r.Body).Decode(&u.mintBody)
			w.WriteHeader(u.mintStatus)
			_, _ = w.Write([]byte(u.mintAnswer))
		case "/index4ai/v1/ingest":
			u.claimHeader = r.Header.Clone()
			b, _ := io.ReadAll(r.Body)
			u.claimBody = string(b)
			w.WriteHeader(u.claimStatus)
			_, _ = w.Write([]byte(u.claimAnswer))
		case "/index4ai/v1/projects":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("POMA_API_BASE_URL", srv.URL)
}

func TestIngestUploadURLMint(t *testing.T) {
	u := &uploadStub{mintStatus: 200, mintAnswer: `{"upload_id":"` + testUploadID + `","method":"PUT","url":"https://storage.example/signed?sig=SECRET","headers":{"Content-Type":"application/pdf","x-goog-content-length-range":"1,1234","x-goog-if-generation-match":"0"},"expires_at":"2026-12-21T10:00:00Z","max_bytes":536870912}`}
	u.start(t)
	_, out, err := IngestUploadURL(context.Background(), nil, IngestUploadURLInput{Token: "tok", Filename: "report.pdf", SizeBytes: 1234, ContentType: "application/pdf", ProjectID: "proj-1"})
	if err != nil || out.Error != "" {
		t.Fatalf("err=%v out.Error=%q", err, out.Error)
	}
	if out.UploadID != testUploadID || out.Method != "PUT" || !strings.Contains(out.URL, "sig=SECRET") || out.Headers["x-goog-if-generation-match"] != "0" || out.MaxBytes != 536870912 {
		t.Fatalf("unexpected output: %+v", out)
	}
	if !strings.Contains(out.NextStep, testUploadID) {
		t.Fatalf("next_step does not name the upload_id: %q", out.NextStep)
	}
	// The answer is data only: no command comes back for the caller to run.
	if b, _ := json.Marshal(out); strings.Contains(string(b), "curl") || strings.Contains(string(b), "UPLOAD_FILE") {
		t.Fatalf("answer carries command text: %s", strings.ReplaceAll(string(b), "SECRET", "x"))
	}
	if u.mintBody["filename"] != "report.pdf" || u.mintBody["size_bytes"] != float64(1234) || u.mintBody["content_type"] != "application/pdf" {
		t.Fatalf("mint body = %v", u.mintBody)
	}
	if got := u.mintHeaders.Get("X-Project-ID"); got != "proj-1" {
		t.Fatalf("X-Project-ID = %q", got)
	}
}

func TestIngestUploadURLRejectsBadInputLocally(t *testing.T) {
	t.Setenv("POMA_API_BASE_URL", "http://127.0.0.1:1")
	for _, in := range []IngestUploadURLInput{
		{Token: "tok", Filename: "", SizeBytes: 1},
		{Token: "tok", Filename: "../a.pdf", SizeBytes: 1},
		{Token: "tok", Filename: "dir/a.pdf", SizeBytes: 1},
		{Token: "tok", Filename: "a.pdf", SizeBytes: 0},
		{Token: "tok", Filename: "a.pdf", SizeBytes: 1, ContentType: "text/plain; x='y'"},
	} {
		_, out, _ := IngestUploadURL(context.Background(), nil, in)
		if out.Code != CodeInvalidInput {
			t.Errorf("%+v: code = %q, want invalid_input", in, out.Code)
		}
	}
	_, out, _ := IngestUploadURL(context.Background(), nil, IngestUploadURLInput{Filename: "a.pdf", SizeBytes: 1})
	if out.Code != CodeMissingToken {
		t.Errorf("no token: code = %q", out.Code)
	}
}

func TestIngestUploadURLRefusals(t *testing.T) {
	for _, c := range []struct {
		name      string
		status    int
		body      string
		code      string
		retryable bool
		mention   string
	}{
		{"unsupported", 501, `{"reason":"upload_url_unsupported","error":"x"}`, CodeUploadUnsupported, false, "file_base64"},
		{"zip", 400, `{"reason":"zip_not_supported"}`, CodeInvalidInput, false, "zip"},
		{"too large", 413, `{"reason":"upload_too_large","max_bytes":536870912}`, CodeInvalidInput, false, "536870912"},
		{"pending cap is terminal", 429, `{"reason":"pending_uploads_cap"}`, CodeInvalidInput, false, "unclaimed"},
		{"fair use", 429, `{"reason":"fair_use_ingest_stopped","retry_after_seconds":30}`, CodeFairUseIngestStopped, true, ""},
		{"storage", 402, `{"reason":"storage_cap_exceeded"}`, CodeStorageCapExceeded, false, ""},
		{"503", 503, `{}`, CodeUpstreamError, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			(&uploadStub{mintStatus: c.status, mintAnswer: c.body}).start(t)
			_, out, _ := IngestUploadURL(context.Background(), nil, IngestUploadURLInput{Token: "tok", Filename: "a.pdf", SizeBytes: 10})
			if out.Code != c.code || out.Retryable != c.retryable || !strings.Contains(out.Error, c.mention) {
				t.Fatalf("code=%q retryable=%v error=%q", out.Code, out.Retryable, out.Error)
			}
		})
	}
}

func TestIngestClaimUpload(t *testing.T) {
	for _, st := range []int{201, 200} { // 200: a retried claim returns the same job
		u := &uploadStub{claimStatus: st, claimAnswer: `{"job_id":"job-up-1"}`}
		u.start(t)
		_, out, _ := GrillIngest(context.Background(), nil, GrillIngestInput{Token: "tok", UploadID: testUploadID, ProjectID: "p1", Attributes: map[string]json.RawMessage{"k": json.RawMessage(`"v"`)}})
		if out.Error != "" || out.JobID != "job-up-1" {
			t.Fatalf("status %d: out = %+v", st, out)
		}
		if u.claimHeader.Get("X-Upload-ID") != testUploadID || u.claimHeader.Get("X-Project-ID") != "p1" || u.claimBody != "" {
			t.Fatalf("claim request: headers=%v body=%q", u.claimHeader, u.claimBody)
		}
		if u.claimHeader.Get("Content-Disposition") != "" || u.claimHeader.Get("X-Remote-URL") != "" {
			t.Fatalf("claim must carry neither Content-Disposition nor X-Remote-URL: %v", u.claimHeader)
		}
		if !strings.Contains(u.claimHeader.Get("X-Attributes"), `"k"`) {
			t.Fatalf("attributes not forwarded: %v", u.claimHeader)
		}
	}
}

func TestIngestClaimUploadInputValidation(t *testing.T) {
	t.Setenv("POMA_API_BASE_URL", "http://127.0.0.1:1")
	for _, in := range []GrillIngestInput{
		{Token: "t", UploadID: testUploadID, URL: "https://example.com/a.pdf"},
		{Token: "t", UploadID: testUploadID, FileBase64: "aGk="},
		{Token: "t", UploadID: "not-a-uuid\r\nX-Evil: 1"},
	} {
		_, out, _ := GrillIngest(context.Background(), nil, in)
		if out.Code != CodeInvalidInput {
			t.Errorf("%+v: code = %q", in, out.Code)
		}
	}
}

func TestIngestClaimUploadRefusals(t *testing.T) {
	for _, c := range []struct {
		status    int
		body      string
		code      string
		retryable bool
	}{
		{404, `{"reason":"upload_not_found"}`, CodeInvalidInput, false},
		{410, `{"reason":"upload_expired"}`, CodeInvalidInput, false},
		{409, `{"reason":"upload_incomplete"}`, CodeInvalidInput, false},
		{409, `{"reason":"upload_size_mismatch"}`, CodeInvalidInput, false},
		{409, `{"reason":"upload_claim_in_progress","retry_after_seconds":3}`, CodeUploadClaimInProgress, true},
		{501, `{"reason":"upload_url_unsupported"}`, CodeUploadUnsupported, false},
		{429, `{"reason":"too_many_jobs"}`, CodeTooManyJobs, true},
	} {
		(&uploadStub{claimStatus: c.status, claimAnswer: c.body}).start(t)
		_, out, _ := GrillIngest(context.Background(), nil, GrillIngestInput{Token: "tok", UploadID: testUploadID})
		if out.Code != c.code || out.Retryable != c.retryable || out.JobID != "" {
			t.Errorf("%d %s: code=%q retryable=%v job=%q error=%q", c.status, c.body, out.Code, out.Retryable, out.JobID, out.Error)
		}
	}
}

func TestIngestBatchWithUploadID(t *testing.T) {
	u := &uploadStub{claimStatus: 201, claimAnswer: `{"job_id":"job-b-1"}`}
	u.start(t)
	_, out, _ := IngestBatch(context.Background(), nil, IngestBatchInput{Token: "tok", Items: []IngestBatchItem{{UploadID: testUploadID}}})
	if out.SubmittedCount != 1 || out.Results[0].JobID != "job-b-1" || out.Results[0].Name != testUploadID {
		t.Fatalf("out = %+v", out)
	}
	if u.claimHeader.Get("X-Upload-ID") != testUploadID {
		t.Fatalf("headers = %v", u.claimHeader)
	}
}

// A 503 on a mint or a claim must not send the caller to look for an indexed document (the shared ingest text):
// a mint indexes nothing and a claim is idempotent.
func TestUploadUnavailableGuidance(t *testing.T) {
	(&uploadStub{mintStatus: 503, mintAnswer: `{"retry_after_seconds":7}`, claimStatus: 503, claimAnswer: `{}`}).start(t)
	_, m, _ := IngestUploadURL(context.Background(), nil, IngestUploadURLInput{Token: "tok", Filename: "a.pdf", SizeBytes: 10})
	_, c, _ := GrillIngest(context.Background(), nil, GrillIngestInput{Token: "tok", UploadID: testUploadID})
	for name, out := range map[string]GrillError{"mint": m.GrillError, "claim": c.GrillError} {
		if out.Code != CodeUpstreamError || !out.Retryable || strings.Contains(out.Error, "docs_list") {
			t.Errorf("%s: %+v", name, out)
		}
	}
	if m.RetryAfterSeconds != 7 || !strings.Contains(c.Error, "same upload_id") {
		t.Errorf("mint retry=%d claim=%q", m.RetryAfterSeconds, c.Error)
	}
}

func TestMintZipRefusalDoesNotRecommendABodyUpload(t *testing.T) {
	(&uploadStub{mintStatus: 400, mintAnswer: `{"reason":"zip_not_supported"}`}).start(t)
	_, out, _ := IngestUploadURL(context.Background(), nil, IngestUploadURLInput{Token: "tok", Filename: "a.zip", SizeBytes: 10})
	if strings.Contains(out.Error, "ingest-upload") || strings.Contains(out.Error, "file_base64") {
		t.Fatalf("error recommends a path that rejects an archive job: %q", out.Error)
	}
}

// The signed URL goes into a shell command on the agent's side: an unusable answer is refused with fixed
// text that never echoes the response (it holds the signed URL). A URL with a quote, a backslash or a
// non-ASCII character is refused too, so one that passes stays literal inside single quotes.
func TestMintAnswerValidation(t *testing.T) {
	good := `"upload_id":"` + testUploadID + `","method":"PUT","url":"https://storage.example/o?sig=SECRET","headers":{"Content-Type":"application/pdf"}`
	for name, body := range map[string]string{
		"http url":         `{"upload_id":"` + testUploadID + `","url":"http://storage.example/o?sig=SECRET"}`,
		"relative url":     `{"upload_id":"` + testUploadID + `","url":"/o?sig=SECRET"}`,
		"post method":      `{"upload_id":"` + testUploadID + `","method":"POST","url":"https://storage.example/o?sig=SECRET"}`,
		"bad header":       `{"upload_id":"` + testUploadID + `","url":"https://storage.example/o?sig=SECRET","headers":{"A b":"x"}}`,
		"header newline":   `{"upload_id":"` + testUploadID + `","url":"https://storage.example/o?sig=SECRET","headers":{"A":"x\nB: y"}}`,
		"odd upload id":    `{"upload_id":"a\r\nX: 1","url":"https://storage.example/o?sig=SECRET"}`,
		"no upload id":     `{"url":"https://storage.example/o?sig=SECRET"}`,
		"url without host": `{"upload_id":"` + testUploadID + `","url":"https://:443/o?sig=SECRET"}`,
		"url fragment":     `{"upload_id":"` + testUploadID + `","url":"https://storage.example/o?sig=SECRET#frag"}`,
		"not json":         `https://storage.example/o?sig=SECRET`,
		"url with space":   `{"upload_id":"` + testUploadID + `","url":"https://storage.example/o x?sig=SECRET"}`,
		"header ctl":       `{"upload_id":"` + testUploadID + `","url":"https://storage.example/o?sig=SECRET","headers":{"A":"x\u001b[31m"}}`,
		"url quote":        `{"upload_id":"` + testUploadID + `","url":"https://storage.example/o?sig=SECRET';id;'"}`,
		"header quote":     `{"upload_id":"` + testUploadID + `","url":"https://storage.example/o?sig=SECRET","headers":{"A":"it's"}}`,
		"header name quot": `{"upload_id":"` + testUploadID + `","url":"https://storage.example/o?sig=SECRET","headers":{"A'b":"x"}}`,
		"url backslash":    `{"upload_id":"` + testUploadID + `","url":"https://storage.example/o?sig=SECRET\\"}`,
		"url curly quote":  `{"upload_id":"` + testUploadID + `","url":"https://storage.example/o?sig=SECRET\u2019"}`,
	} {
		t.Run(name, func(t *testing.T) {
			(&uploadStub{mintStatus: 200, mintAnswer: body}).start(t)
			_, out, _ := IngestUploadURL(context.Background(), nil, IngestUploadURLInput{Token: "tok", Filename: "a.pdf", SizeBytes: 10})
			if out.Code != CodeParseError || out.URL != "" || strings.Contains(out.Error, "SECRET") {
				t.Fatalf("code=%q url=%q error=%q", out.Code, out.URL, out.Error)
			}
		})
	}
	(&uploadStub{mintStatus: 200, mintAnswer: `{` + good + `}`}).start(t)
	_, out, _ := IngestUploadURL(context.Background(), nil, IngestUploadURLInput{Token: "tok", Filename: "a.pdf", SizeBytes: 10})
	if out.Error != "" || out.URL != "https://storage.example/o?sig=SECRET" || out.Headers["Content-Type"] != "application/pdf" {
		t.Fatalf("a good answer was refused or altered: headers=%v error=%q", out.Headers, out.Error)
	}
}

// The caller writes its own upload command and carries the signed URL as one single-quoted argument. A real
// shell must hand a URL that passes validation back unchanged and run nothing.
func TestAcceptedURLStaysLiteralInSingleQuotes(t *testing.T) {
	m := &uploadMint{UploadID: testUploadID, Method: "PUT", URL: "https://h.example/o?a=b&c=$(touch${IFS}/nonexistent/pwn)`id`;x|y\"z"}
	if msg := validateUploadMint(m); msg != "" {
		t.Fatalf("fixture refused: %s", msg)
	}
	got, err := exec.Command("sh", "-c", "printf %s '"+m.URL+"'").Output()
	if err != nil || string(got) != m.URL {
		t.Errorf("%q -> %q, %v", m.URL, got, err)
	}
}

// The upload command lives in the tool description, the plugin skill and the README. An agent runs the
// skill's copy, which no compiler sees, so all three must be the same line.
func TestUploadCommandIsTheSameEverywhere(t *testing.T) {
	if !strings.Contains(ingestUploadURLTool.Description, "`"+uploadCommand+"`") {
		t.Error("the tool description does not carry uploadCommand")
	}
	for _, path := range []string{"../plugins/index4ai/skills/index4ai-add-documents/SKILL.md", "../README.md"} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); strings.HasPrefix(l, "curl ") && strings.Contains(l, "-X PUT") {
				lines = append(lines, l)
			}
		}
		if len(lines) != 1 || lines[0] != uploadCommand {
			t.Errorf("%s: upload command lines = %q, want exactly %q", path, lines, uploadCommand)
		}
	}
}

// That command, run by a real shell and real curl against a local stub, with the placeholders filled the way
// the skill says. The file name holds a space, a bracket range, a single quote and a command substitution,
// and the URL query holds shell metacharacters: all of it must arrive literally, and nothing may run.
// -g matters here: without it curl globs [1-1] in the path and the brackets in the URL.
func TestUploadCommandRuns(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not installed")
	}
	type request struct {
		method, query string
		header        http.Header
		body          string
	}
	seen := make(chan request, 8) // room for the extra requests a globbed URL would send, so they fail below
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen <- request{r.Method, r.URL.RawQuery, r.Header.Clone(), string(b)}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	name := "Q1 report [1-1] it's $(touch pwn).pdf"
	body := "%PDF-1.7 literal bytes"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	// What curl would send if it globbed the bracket range in the path.
	if err := os.WriteFile(filepath.Join(dir, strings.Replace(name, "[1-1]", "1", 1)), []byte("globbed"), 0o600); err != nil {
		t.Fatal(err)
	}
	query := "X-Goog-Signature=abc123&x=[1-2]$(touch${IFS}pwn2)`id`;y|z"
	cmd := strings.NewReplacer(
		"CONTENT_TYPE", "application/pdf",
		"SIZE_BYTES", strconv.Itoa(len(body)),
		"FILE_PATH", strings.ReplaceAll(filepath.Join(dir, name), "'", `'\''`),
		"SIGNED_URL", srv.URL+"/bucket/object.pdf?"+query, // the stub is plain http; a real signed URL is https
	).Replace(uploadCommand)
	c := exec.Command("sh", "-c", cmd)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "200" {
		t.Fatalf("command printed %q, %v", out, err)
	}
	if n := len(seen); n != 1 {
		t.Fatalf("the stub saw %d requests, want 1", n)
	}
	r := <-seen
	if r.method != http.MethodPut || r.body != body || r.query != query {
		t.Errorf("method=%q body=%q query=%q", r.method, r.body, r.query)
	}
	for k, want := range map[string]string{"Content-Type": "application/pdf", "x-goog-content-length-range": "1," + strconv.Itoa(len(body)), "x-goog-if-generation-match": "0"} {
		if got := r.header.Get(k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "pwn") {
			t.Errorf("the command ran part of its arguments: %s was created", e.Name())
		}
	}
}
