package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testSignedURL = "https://storage.example.com/bucket/obj?X-Goog-Signature=SECRETSIG"

func uploadStub(t *testing.T, mint, ingest http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index4ai/v1/ingest/upload-url":
			mint(w, r)
		case "/index4ai/v1/ingest":
			ingest(w, r)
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

func mintOK(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write([]byte(`{"upload_id":"up_123","method":"PUT","url":"` + testSignedURL + `","headers":{"Content-Type":"application/pdf","x-goog-content-length-range":"0,10"},"expires_at":"2026-12-14T16:00:00Z","max_bytes":536870912}`))
}

func refuse(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestUploadURLMint(t *testing.T) {
	uploadStub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method %s", r.Method)
		}
		if r.Header.Get("X-Project-ID") != "proj-1" {
			t.Errorf("X-Project-ID = %q", r.Header.Get("X-Project-ID"))
		}
		var got map[string]any
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		if got["filename"] != "report.pdf" || got["size_bytes"] != float64(10) || got["content_type"] != "application/pdf" {
			t.Errorf("body = %s", b)
		}
		mintOK(w, r)
	}, nil)
	res, out, err := UploadURL(context.Background(), nil, UploadURLInput{Token: "tok", ProjectID: "proj-1", Filename: "/tmp/dir/report.pdf", SizeBytes: 10, ContentType: "application/pdf"})
	if err != nil || out.Error != "" || res != nil {
		t.Fatalf("res=%v err=%v out.Error=%q", res, err, out.Error)
	}
	if out.UploadID != "up_123" || out.URL != testSignedURL || out.Method != "PUT" || out.MaxBytes != 536870912 || out.Headers["Content-Type"] != "application/pdf" {
		t.Fatalf("out = %+v", out)
	}
	want := "curl -sS --fail -X PUT -H 'Content-Type: application/pdf' -H 'x-goog-content-length-range: 0,10' -T <path-to-file> '" + testSignedURL + "'"
	if out.Curl != want {
		t.Fatalf("curl = %q\nwant   %q", out.Curl, want)
	}
}

// The signed URL is a credential: it must not reach the log.
func TestUploadURLNeverLogsSignedURL(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)
	uploadStub(t, mintOK, nil)
	if _, out, _ := UploadURL(context.Background(), nil, UploadURLInput{Token: "tok", Filename: "a.pdf", SizeBytes: 5}); out.Error != "" {
		t.Fatal(out.Error)
	}
	if strings.Contains(buf.String(), "SECRETSIG") || strings.Contains(buf.String(), "storage.example.com") {
		t.Fatalf("log contains the signed URL: %s", buf.String())
	}
}

func TestUploadURLInputValidation(t *testing.T) {
	uploadStub(t, mintOK, nil)
	for name, in := range map[string]UploadURLInput{
		"no token":      {Filename: "a.pdf", SizeBytes: 5},
		"no filename":   {Token: "t", SizeBytes: 5},
		"dot filename":  {Token: "t", Filename: "..", SizeBytes: 5},
		"zero size":     {Token: "t", Filename: "a.pdf"},
		"negative size": {Token: "t", Filename: "a.pdf", SizeBytes: -1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("POMA_API_JWT_SECRET", "")
			res, out, _ := UploadURL(context.Background(), nil, in)
			if res == nil || !res.IsError || out.Code == "" {
				t.Fatalf("want a classified error, got res=%v out=%+v", res, out)
			}
		})
	}
}

func TestUploadURLMintRefusals(t *testing.T) {
	const leak = "INTERNAL-HOST-10.1.2.3"
	for name, tc := range map[string]struct {
		status    int
		body      string
		code      string
		retryable bool
	}{
		"not found":          {404, `{"error":"` + leak + `"}`, CodeUploadUnsupported, false},
		"not implemented":    {501, `{"reason":"upload_url_unsupported","error":"` + leak + `"}`, CodeUploadUnsupported, false},
		"bad request":        {400, `{"reason":"filename_invalid","error":"` + leak + `"}`, CodeInvalidInput, false},
		"too large":          {413, `{"error":"` + leak + `"}`, CodeInvalidInput, false},
		"storage cap":        {402, `{"reason":"storage_cap_exceeded"}`, CodeStorageCapExceeded, false},
		"unavailable":        {503, `{"reason":"orga_access_unavailable","retry_after_seconds":5}`, CodeUpstreamError, true},
		"method not allowed": {405, `{}`, CodeUploadUnsupported, false},
		"unknown 500":        {500, `{"error":"boom"}`, CodeUpstreamError, true},
		"unauthenticated":    {401, `{}`, CodeAuthExpired, false},
		"fair use throttle":  {429, `{"reason":"fair_use_ingest_stopped","retry_after_seconds":30}`, CodeFairUseIngestStopped, true},
	} {
		t.Run(name, func(t *testing.T) {
			uploadStub(t, refuse(tc.status, tc.body), nil)
			res, out, _ := UploadURL(context.Background(), nil, UploadURLInput{Token: "tok", Filename: "a.pdf", SizeBytes: 5})
			if res == nil || !res.IsError {
				t.Fatal("want IsError")
			}
			if out.Code != tc.code || out.Retryable != tc.retryable {
				t.Fatalf("code=%q retryable=%v, want %q %v (error: %s)", out.Code, out.Retryable, tc.code, tc.retryable, out.Error)
			}
			if tc.status != 500 && strings.Contains(out.Error, leak) {
				t.Fatalf("upstream text leaked: %s", out.Error)
			}
		})
	}
}

// A malformed or hostile mint answer never reaches the agent, and the error
// does not repeat it.
func TestUploadURLRejectsUnsafeMint(t *testing.T) {
	for name, body := range map[string]string{
		"http url":       `{"upload_id":"u1","url":"http://storage.example.com/o?sig=SECRETSIG"}`,
		"no url":         `{"upload_id":"u1"}`,
		"bad method":     `{"upload_id":"u1","method":"POST","url":"` + testSignedURL + `"}`,
		"bad upload id":  `{"upload_id":"a b;rm","url":"` + testSignedURL + `"}`,
		"header newline": `{"upload_id":"u1","url":"` + testSignedURL + `","headers":{"X-A":"v\r\nX-B: 1"}}`,
		"header name":    `{"upload_id":"u1","url":"` + testSignedURL + `","headers":{"X A":"v"}}`,
		"not json":       `<html>proxy page</html>`,
	} {
		t.Run(name, func(t *testing.T) {
			uploadStub(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }, nil)
			res, out, _ := UploadURL(context.Background(), nil, UploadURLInput{Token: "tok", Filename: "a.pdf", SizeBytes: 5})
			if res == nil || !res.IsError || out.Code != CodeParseError || out.URL != "" {
				t.Fatalf("res=%v out=%+v", res, out)
			}
			if strings.Contains(out.Error, "SECRETSIG") || strings.Contains(out.Error, "proxy page") {
				t.Fatalf("error repeats the response: %s", out.Error)
			}
		})
	}
}

func TestUploadCurlQuotesHostileValues(t *testing.T) {
	m := &uploadMint{URL: "https://h.example/o?a='$(id)'", Headers: map[string]string{"X-A": "it's"}}
	got := uploadCurl(m)
	if !strings.Contains(got, `-H 'X-A: it'\''s'`) || !strings.Contains(got, `'https://h.example/o?a='\''$(id)'\'''`) {
		t.Fatalf("curl not quoted: %s", got)
	}
}

func TestIngestByUploadID(t *testing.T) {
	uploadStub(t, nil, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Upload-ID") != "up_123" || r.Header.Get("X-Remote-URL") != "" || r.Header.Get("X-Project-ID") != "proj-1" {
			t.Errorf("headers = %v", r.Header)
		}
		if b, _ := io.ReadAll(r.Body); len(b) != 0 {
			t.Errorf("body = %q, want none", b)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"job_id":"job-9"}`))
	})
	_, out, err := GrillIngest(context.Background(), nil, GrillIngestInput{Token: "tok", ProjectID: "proj-1", UploadID: "up_123", Filename: "ignored.pdf"})
	if err != nil || out.Error != "" || out.JobID != "job-9" {
		t.Fatalf("err=%v out=%+v", err, out)
	}
}

func TestIngestUploadIDValidation(t *testing.T) {
	uploadStub(t, nil, func(http.ResponseWriter, *http.Request) { t.Error("must not reach the API") })
	for name, in := range map[string]GrillIngestInput{
		"with url":    {Token: "t", UploadID: "up_1", URL: "https://example.com/a.pdf"},
		"with base64": {Token: "t", UploadID: "up_1", FileBase64: "aGk="},
		"bad id":      {Token: "t", UploadID: "up 1\r\nX-Evil: 1"},
	} {
		t.Run(name, func(t *testing.T) {
			res, out, _ := GrillIngest(context.Background(), nil, in)
			if res == nil || !res.IsError || out.Code != CodeInvalidInput {
				t.Fatalf("res=%v out=%+v", res, out)
			}
		})
	}
}

func TestIngestUploadClaimRefusals(t *testing.T) {
	const leak = "INTERNAL-HOST-10.1.2.3"
	for name, tc := range map[string]struct {
		status int
		body   string
		code   string
	}{
		"incomplete":    {409, `{"reason":"upload_incomplete","error":"` + leak + `"}`, CodeUploadIncomplete},
		"size mismatch": {409, `{"reason":"upload_size_mismatch","error":"` + leak + `"}`, CodeUploadSizeMismatch},
		"legacy code":   {409, `{"code":"upload_incomplete"}`, CodeUploadIncomplete},
		"unknown id":    {404, `{"error":"` + leak + `"}`, CodeInvalidInput},
		"expired":       {410, `{}`, CodeInvalidInput},
		"unsupported":   {501, `{"error":"` + leak + `"}`, CodeUploadUnsupported},
		"storage cap":   {402, `{"reason":"storage_cap_exceeded"}`, CodeStorageCapExceeded},
		"job capacity":  {429, `{"retry_after_seconds":5}`, CodeTooManyJobs},
	} {
		t.Run(name, func(t *testing.T) {
			uploadStub(t, nil, refuse(tc.status, tc.body))
			res, out, _ := GrillIngest(context.Background(), nil, GrillIngestInput{Token: "tok", UploadID: "up_123"})
			if res == nil || !res.IsError || out.Code != tc.code {
				t.Fatalf("res=%v code=%q want %q (error: %s)", res, out.Code, tc.code, out.Error)
			}
			if out.Retryable != isRetryableCode(tc.code, 0) {
				t.Fatalf("retryable=%v for %s", out.Retryable, tc.code)
			}
			if strings.Contains(out.Error, leak) {
				t.Fatalf("upstream text leaked: %s", out.Error)
			}
		})
	}
}

// An unrecognised 409 on a claim is not mislabelled as an upload problem.
func TestIngestUploadClaimUnknown409(t *testing.T) {
	uploadStub(t, nil, refuse(409, `{"reason":"something_new"}`))
	_, out, _ := GrillIngest(context.Background(), nil, GrillIngestInput{Token: "tok", UploadID: "up_123"})
	if out.Code != CodeUpstreamError {
		t.Fatalf("code = %q, want upstream_error", out.Code)
	}
}

func TestIngestBatchWithUploadID(t *testing.T) {
	uploadStub(t, nil, func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Upload-ID")
		if id == "" && r.Header.Get("X-Remote-URL") == "" {
			t.Errorf("neither source header set: %v", r.Header)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"job_id":"job-` + id + `"}`))
	})
	_, out, _ := IngestBatch(context.Background(), nil, IngestBatchInput{Token: "tok", Concurrency: 1, Items: []IngestBatchItem{
		{UploadID: "up_1"}, {URL: "https://example.com/a.pdf"},
	}})
	if out.SubmittedCount != 2 || out.Results[0].JobID != "job-up_1" || out.Results[0].Name != "up_1" {
		t.Fatalf("out = %+v", out)
	}
}

// A replayed claim returns the same job and may answer 200.
func TestIngestUploadClaimReplayAnswers200(t *testing.T) {
	uploadStub(t, nil, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"job_id":"job-9"}`)) })
	_, out, _ := GrillIngest(context.Background(), nil, GrillIngestInput{Token: "tok", UploadID: "up_123"})
	if out.Error != "" || out.JobID != "job-9" {
		t.Fatalf("out = %+v", out)
	}
	// Only a claim gets that leniency: a url ingest still needs 201.
	_, out, _ = GrillIngest(context.Background(), nil, GrillIngestInput{Token: "tok", URL: "https://example.com/a.pdf"})
	if out.Code != CodeUpstreamError {
		t.Fatalf("url ingest on 200: code = %q", out.Code)
	}
}

func TestUploadIDAcceptsCommonIDShapes(t *testing.T) {
	for _, id := range []string{"up_123", "3f2b8c1e-0000-4000-8000-123456789abc", "a.b:c+d/e=f~g"} {
		if !uploadIDRe.MatchString(id) {
			t.Errorf("%q rejected", id)
		}
	}
	for _, id := range []string{"", "a b", "a\r\nX: 1", strings.Repeat("a", 257)} {
		if uploadIDRe.MatchString(id) {
			t.Errorf("%q accepted", id)
		}
	}
}

func TestUploadURLMint503IsNotWordedAsIngest(t *testing.T) {
	uploadStub(t, refuse(503, `{}`), nil)
	_, out, _ := UploadURL(context.Background(), nil, UploadURLInput{Token: "tok", Filename: "a.pdf", SizeBytes: 5})
	if out.Code != CodeUpstreamError || !out.Retryable || strings.Contains(out.Error, "docs_list") {
		t.Fatalf("out = %+v", out)
	}
}
