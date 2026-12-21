package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	u := &uploadStub{mintStatus: 200, mintAnswer: `{"upload_id":"` + testUploadID + `","method":"PUT","url":"https://storage.example/signed?sig=SECRET","headers":{"Content-Type":"application/pdf","x-goog-if-generation-match":"0"},"expires_at":"2026-12-21T10:00:00Z","max_bytes":536870912}`}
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
