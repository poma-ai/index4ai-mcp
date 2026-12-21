package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A body the tools cannot parse can be anything a proxy or an upstream bug returns, including internal
// host names. It must never reach the caller: the parse_error text is fixed.
const internalBody = `<html>upstream connect error to internal-svc.corp.example:8443</html>`

func stubWithBody(t *testing.T, status int, paths ...string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, p := range paths {
			if r.URL.Path == "/index4ai/v1"+p {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(internalBody))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("POMA_API_BASE_URL", srv.URL)
}

func TestParseErrorsDoNotEchoUpstreamBody(t *testing.T) {
	t.Run("projects/info", func(t *testing.T) {
		stubWithBody(t, http.StatusOK, "/projects/info")
		_, out, _ := GrillProjects(context.Background(), nil, GrillProjectsInput{Token: projectKeyPrefix + "abc"})
		if out.Code != CodeParseError || strings.Contains(out.Error, "internal-svc") {
			t.Fatalf("code=%q error=%q", out.Code, out.Error)
		}
	})
	t.Run("ingest tool", func(t *testing.T) {
		stubWithBody(t, http.StatusCreated, "/ingest")
		_, out, _ := GrillIngest(context.Background(), nil, GrillIngestInput{Token: "tok", URL: "https://example.com/a.pdf"})
		if out.Code != CodeParseError || strings.Contains(out.Error, "internal-svc") {
			t.Fatalf("code=%q error=%q", out.Code, out.Error)
		}
	})
	t.Run("ingest-upload handler", func(t *testing.T) {
		stubWithBody(t, http.StatusCreated, "/ingest")
		req := httptest.NewRequest(http.MethodPost, "/ingest-upload?filename=a.txt", strings.NewReader("hello"))
		req = req.WithContext(WithAPIToken(req.Context(), "tok"))
		rec := httptest.NewRecorder()
		HandleIngestUpload(rec, req)
		if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "internal-svc") || !strings.Contains(rec.Body.String(), CodeParseError) {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})
}

// An unrecognised 403 (a gateway or WAF page) must not be echoed either; a JSON error field still is,
// bounded and cleaned, as for every other generic HTTP error.
func TestForbiddenDoesNotEchoRawBody(t *testing.T) {
	msg, code := interpretAuthError(context.Background(), "", http.StatusForbidden, []byte(internalBody), "op")
	if code != CodeForbidden || strings.Contains(msg, "internal-svc") || strings.Contains(msg, "Response:") {
		t.Fatalf("code=%q msg=%q", code, msg)
	}
	msg, _ = interpretAuthError(context.Background(), "", http.StatusForbidden, []byte(`{"error":"key revoked"}`), "op")
	if !strings.Contains(msg, "Server: key revoked") {
		t.Fatalf("msg=%q", msg)
	}
}
