package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Every refusal is classified by its reason, never by the status code alone.
// These cases cover each documented status/reason pair on ingest, the unknown
// 402/429 reason fallbacks, and the 503 fail-closed answer.
func TestIngestRefusalsByReason(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantCode  string
		wantRetry bool
		wantAfter int
		want      []string
		notWant   []string
	}{
		{"402 quota_exceeded is credits", 402, `{"code":402,"reason":"quota_exceeded","error":"quota exceeded"}`,
			CodePaymentRequired, false, 0, []string{"credits exhausted"}, nil},
		{"402 storage_cap_exceeded is not credits", 402, `{"code":402,"reason":"storage_cap_exceeded","error":"quota exceeded"}`,
			CodeStorageCapExceeded, false, 0, []string{"storage or file allowance", "Delete documents", "does not help"}, []string{"credits exhausted"}},
		{"402 orga_subscription_required carries the org", 402, `{"code":402,"reason":"orga_subscription_required","orga_id":"org-1","error":"quota exceeded"}`,
			CodeOrgaSubscriptionRequired, false, 0, []string{"organisation subscription required", "org-1"}, []string{"credits exhausted"}},
		{"402 unknown reason shows the reason", 402, `{"code":402,"reason":"brand_new","error":"x"}`,
			CodePaymentRequired, false, 0, []string{"reason: brand_new"}, []string{"credits exhausted"}},
		{"429 too_many_jobs is job capacity", 429, `{"code":429,"reason":"too_many_jobs","error":"full","retry_after_seconds":7}`,
			CodeTooManyJobs, true, 7, []string{"job queue full"}, nil},
		{"429 fair_use_ingest_stopped is not job capacity", 429, `{"code":429,"reason":"fair_use_ingest_stopped","error":"Ingest paused by fair use","retry_after_seconds":3600}`,
			CodeFairUseIngestStopped, true, 3600, []string{"paused by fair use", "does not help"}, []string{"job queue full"}},
		{"429 unknown reason shows the reason", 429, `{"code":429,"reason":"brand_new","retry_after_seconds":9}`,
			CodeUpstreamError, true, 9, []string{"reason: brand_new"}, []string{"job queue full", "fair use"}},
		{"503 fails closed and is retriable", 503, `{"error":"unavailable"}`,
			CodeUpstreamError, true, 5, []string{"temporarily unavailable", "outcome is unknown"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			t.Setenv("POMA_API_BASE_URL", srv.URL)
			_, out, err := GrillIngest(context.Background(), nil, GrillIngestInput{Token: "tok", URL: "https://example.com/a.pdf"})
			if err != nil {
				t.Fatal(err)
			}
			if out.Code != tt.wantCode || out.Retryable != tt.wantRetry || out.RetryAfterSeconds != tt.wantAfter {
				t.Fatalf("code=%q retryable=%v after=%d, want %q %v %d (error: %s)", out.Code, out.Retryable, out.RetryAfterSeconds, tt.wantCode, tt.wantRetry, tt.wantAfter, out.Error)
			}
			for _, w := range tt.want {
				if !strings.Contains(out.Error, w) {
					t.Errorf("message missing %q: %s", w, out.Error)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(out.Error, w) {
					t.Errorf("message must not contain %q: %s", w, out.Error)
				}
			}
		})
	}
}

// A throttled search is retried (bounded) and succeeds when the throttle
// clears; a persistent throttle is reported as a throttle, not a failure.
func TestSearchFairUseThrottle(t *testing.T) {
	throttled := `{"code":429,"reason":"fair_use_search_throttled","error":"slow down","retry_after_seconds":30}`
	run := func(t *testing.T, throttledCalls int32, throttled string) (GrillSearchOutput, int32, []time.Duration) {
		var calls int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/index4ai/v1/search" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			if atomic.AddInt32(&calls, 1) <= throttledCalls {
				w.WriteHeader(429)
				_, _ = w.Write([]byte(throttled))
				return
			}
			_, _ = w.Write([]byte(`{"context":"found"}`))
		}))
		t.Cleanup(srv.Close)
		t.Setenv("POMA_API_BASE_URL", srv.URL)
		var waits []time.Duration
		old := throttleSleep
		throttleSleep = func(_ context.Context, d time.Duration) bool { waits = append(waits, d); return true }
		t.Cleanup(func() { throttleSleep = old })
		_, out, err := GrillSearch(context.Background(), nil, GrillSearchInput{Token: "tok", Query: "q"})
		if err != nil {
			t.Fatal(err)
		}
		return out, atomic.LoadInt32(&calls), waits
	}

	t.Run("recovers after one throttle, wait is capped", func(t *testing.T) {
		out, calls, waits := run(t, 1, throttled)
		if out.Error != "" || calls != 2 {
			t.Fatalf("error=%q calls=%d, want success on call 2", out.Error, calls)
		}
		if len(waits) != 1 || waits[0] != searchThrottleMaxWait {
			t.Fatalf("waits=%v, want one wait capped at %v", waits, searchThrottleMaxWait)
		}
	})
	t.Run("huge or non-positive retry hints neither overflow nor retry at once", func(t *testing.T) {
		for _, secs := range []string{"9999999999999", "0", "-5"} {
			body := `{"code":429,"reason":"fair_use_search_throttled","error":"x","retry_after_seconds":` + secs + `}`
			_, calls, waits := run(t, 1, body)
			if calls != 2 || len(waits) != 1 || waits[0] <= 0 || waits[0] > searchThrottleMaxWait {
				t.Fatalf("retry_after_seconds=%s: calls=%d waits=%v, want one wait in (0, %v]", secs, calls, waits, searchThrottleMaxWait)
			}
		}
	})
	t.Run("persistent throttle is reported as throttled and retryable", func(t *testing.T) {
		out, calls, _ := run(t, 100, throttled)
		if calls != int32(1+searchThrottleRetries) {
			t.Fatalf("calls=%d, want %d", calls, 1+searchThrottleRetries)
		}
		if out.Code != CodeFairUseSearchThrottled || !out.Retryable || out.RetryAfterSeconds != 30 {
			t.Fatalf("code=%q retryable=%v after=%d", out.Code, out.Retryable, out.RetryAfterSeconds)
		}
		if !strings.Contains(out.Error, "throttled") {
			t.Fatalf("message should say throttled: %s", out.Error)
		}
	})
}

// A job admitted earlier can end with status code 429 and detail
// "fair use: ingest paused"; the message must not point at job capacity.
func TestRetryableContractIncludesFairUse(t *testing.T) {
	for _, c := range []string{CodeFairUseIngestStopped, CodeFairUseSearchThrottled} {
		if !isRetryableCode(c, 0) {
			t.Errorf("%s must be retryable", c)
		}
	}
	for _, c := range []string{CodeStorageCapExceeded, CodeOrgaSubscriptionRequired, CodePaymentRequired} {
		if isRetryableCode(c, 0) {
			t.Errorf("%s must be terminal", c)
		}
	}
}

// /ingest-upload shares the classifier with the MCP ingest tools, so every
// refusal must come back with the same code, retry hint and HTTP status.
func TestIngestUploadRefusalsByReason(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		wantCode  string
		wantRetry bool
		wantAfter int
	}{
		{"402 quota_exceeded", 402, `{"reason":"quota_exceeded"}`, CodePaymentRequired, false, 0},
		{"402 storage_cap_exceeded", 402, `{"reason":"storage_cap_exceeded"}`, CodeStorageCapExceeded, false, 0},
		{"402 orga_subscription_required", 402, `{"reason":"orga_subscription_required","orga_id":"o1"}`, CodeOrgaSubscriptionRequired, false, 0},
		{"402 unknown reason", 402, `{"reason":"brand_new"}`, CodePaymentRequired, false, 0},
		{"429 too_many_jobs", 429, `{"reason":"too_many_jobs","retry_after_seconds":7}`, CodeTooManyJobs, true, 7},
		{"429 no reason stays too_many_jobs", 429, `{}`, CodeTooManyJobs, true, 5},
		{"429 fair_use_ingest_stopped", 429, `{"reason":"fair_use_ingest_stopped","retry_after_seconds":3600}`, CodeFairUseIngestStopped, true, 3600},
		{"429 unknown reason", 429, `{"reason":"brand_new","retry_after_seconds":9}`, CodeUpstreamError, true, 9},
		{"503 keeps its retry hint", 503, `<html>bad gateway</html>`, CodeUpstreamError, true, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			t.Setenv("POMA_API_BASE_URL", srv.URL)
			req := httptest.NewRequest(http.MethodPost, "/ingest-upload", strings.NewReader("hello world"))
			req = req.WithContext(WithAPIToken(req.Context(), "tok"))
			rec := httptest.NewRecorder()
			HandleIngestUpload(rec, req)
			if rec.Code != tt.status {
				t.Fatalf("http status = %d, want %d", rec.Code, tt.status)
			}
			var got GrillError
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("%v: %s", err, rec.Body.String())
			}
			if got.Code != tt.wantCode || got.Retryable != tt.wantRetry || got.RetryAfterSeconds != tt.wantAfter {
				t.Fatalf("code=%q retryable=%v after=%d, want %q %v %d: %s", got.Code, got.Retryable, got.RetryAfterSeconds, tt.wantCode, tt.wantRetry, tt.wantAfter, got.Error)
			}
		})
	}
}

// Message content: the remedies named for 402s, and the 503 claims only what is known.
func TestRefusalMessageContent(t *testing.T) {
	msg := func(status int, body string) string {
		m, _ := interpretAuthError(context.Background(), "tok", status, []byte(body), "op")
		return m
	}
	for _, c := range []struct {
		name, got string
		want      []string
	}{
		{"quota_exceeded covers an ended subscription", msg(402, `{"reason":"quota_exceeded"}`), []string{"subscription has ended", "renew"}},
		{"storage cap covers no subscription", msg(402, `{"reason":"storage_cap_exceeded"}`), []string{"no subscription covers the project, subscribe"}},
	} {
		for _, w := range c.want {
			if !strings.Contains(c.got, w) {
				t.Errorf("%s: missing %q in %s", c.name, w, c.got)
			}
		}
	}
	ge, _ := ingestUnavailable(503, []byte(`<html>proxy</html>`), "op")
	if strings.Contains(ge.Error, "NOT ingested") || !strings.Contains(ge.Error, "outcome is unknown") || !strings.Contains(ge.Error, "deduplicated") {
		t.Errorf("503 wording: %s", ge.Error)
	}
}

// The new refusal branches never echo upstream text: fixed wording, the HTTP
// status, a reason only when it is a plain identifier, and the retry delay.
func TestRefusalMessagesDoNotEchoUpstream(t *testing.T) {
	const leak = "internal-host.corp.example"
	bodies := []string{
		`<html>` + leak + `</html>`,
		`{"reason":"` + leak + `","error":"` + leak + `"}`,
		`{"reason":"brand_new","error":"` + leak + `"}`,
	}
	for _, b := range bodies {
		for name, status := range map[string]int{"402": 402, "429": 429, "503": 503} {
			var msg string
			switch status {
			case 402:
				msg, _ = interpretAuthError(context.Background(), "tok", 402, []byte(b), "op")
			case 429:
				g, _ := interpretUnknownTooManyRequests(429, []byte(b), "op")
				msg = g.Error
			case 503:
				g, _ := ingestUnavailable(503, []byte(b), "op")
				msg = g.Error
			}
			if strings.Contains(msg, leak) {
				t.Errorf("%s message echoes upstream text: %s", name, msg)
			}
		}
	}
	for _, r := range []string{"fair_use_search_throttled", "fair_use_ingest_stopped"} {
		g, _ := interpretFairUse(429, []byte(`{"reason":"`+r+`","error":"`+leak+`"}`), "op")
		if strings.Contains(g.Error, leak) {
			t.Errorf("%s message echoes upstream text: %s", r, g.Error)
		}
	}
	for in, want := range map[string]string{"brand_new": "brand_new", "Bad Reason!": "none given", "": "none given", strings.Repeat("a", 65): "none given"} {
		if got := publicReason(in); got != want {
			t.Errorf("publicReason(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIngestUnavailableDoesNotNameJobsStatus(t *testing.T) {
	g, _ := ingestUnavailable(503, nil, "op")
	if strings.Contains(g.Error, "index4ai_jobs_status") || !strings.Contains(g.Error, "index4ai_docs_list") {
		t.Fatalf("503 advice: %s", g.Error)
	}
}

// The status `detail` is an object in the API spec. Whatever its shape, it must
// never invalidate the status event, and the fair-use pause must be recognised
// in error or in the derived detail text, on every path that reports a job.
func TestStatusDetailShapes(t *testing.T) {
	tests := []struct {
		name, detail string
		wantText     string
		wantPaused   bool
	}{
		{"string", `"fair use: ingest paused"`, "fair use: ingest paused", true},
		{"object error", `{"error":"Fair Use: Ingest Paused"}`, "Fair Use: Ingest Paused", true},
		{"object message", `{"message":"invalid input"}`, "invalid input", false},
		{"object other fields", `{"x":1}`, `{"x":1}`, false},
		{"array", `["a","b"]`, `["a","b"]`, false},
		{"null", `null`, "", false},
		{"number", `42`, "42", false},
		{"object with host", `{"error":"502 from internal-host.corp.example"}`, "502 from internal-host.corp.example", false},
		{"string with host", `"502 bad gateway internal-host.corp.example"`, "502 bad gateway internal-host.corp.example", false},
		{"long object is truncated", `{"x":"` + strings.Repeat("y", 400) + `"}`, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := `{"status":"failed","is_terminal":true,"error":"boom","detail":` + tt.detail + `}`
			var s jobStatusFull
			if err := json.Unmarshal([]byte(ev), &s); err != nil {
				t.Fatalf("detail shape invalidated the status: %v", err)
			}
			if s.Status != "failed" || !s.IsTerminal || s.Error != "boom" {
				t.Fatalf("status fields damaged: %+v", s)
			}
			if tt.wantText != "" && s.Detail != tt.wantText {
				t.Fatalf("Detail = %q, want %q", s.Detail, tt.wantText)
			}
			if tt.name == "long object is truncated" && len([]rune(s.Detail)) > detailTextMax+3 {
				t.Fatalf("detail not truncated: %d", len(s.Detail))
			}
			if jobFairUsePaused(&s) != tt.wantPaused {
				t.Fatalf("paused = %v, want %v", jobFairUsePaused(&s), tt.wantPaused)
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/status/v1/jobs/") {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("event: job_status\ndata: " + ev + "\n\n"))
					return
				}
				if strings.HasPrefix(r.URL.Path, "/index4ai/v1/ingest") {
					w.WriteHeader(201)
					_, _ = w.Write([]byte(`{"job_id":"j1"}`))
					return
				}
				_, _ = w.Write([]byte(ev))
			}))
			defer srv.Close()
			t.Setenv("POMA_API_BASE_URL", srv.URL)

			// detail text must never reach any tool output.
			noLeak := func(where, e string) {
				if strings.Contains(e, "internal-host.corp.example") {
					t.Errorf("%s echoes detail text: %q", where, e)
				}
			}
			hint := func(e string) bool { return strings.Contains(e, "fresh ingest") }
			_, st, err := GrillJobsStatus(context.Background(), nil, GrillJobsStatusInput{Token: "tok", JobIDs: []string{"j1"}})
			if err != nil || len(st.Results) != 1 || st.Results[0].Code != CodeJobFailed || st.Results[0].Status != "failed" {
				t.Fatalf("jobs_status: %v %+v", err, st)
			}
			noLeak("jobs_status", st.Results[0].Error)
			if hint(st.Results[0].Error) != tt.wantPaused {
				t.Fatalf("jobs_status hint = %v, want %v: %q", hint(st.Results[0].Error), tt.wantPaused, st.Results[0].Error)
			}
			_, rs, err := GrillIngestResume(context.Background(), nil, GrillIngestResumeInput{JobID: "j1", Token: "tok"})
			if err != nil || rs.Code != CodeJobFailed || len(rs.Events) != 1 {
				t.Fatalf("resume dropped or misclassified the terminal event: %v %+v", err, rs)
			}
			noLeak("resume", rs.Error)
			if hint(rs.Error) != tt.wantPaused {
				t.Fatalf("resume hint = %v, want %v: %q", hint(rs.Error), tt.wantPaused, rs.Error)
			}
			_, sy, err := GrillIngestSync(context.Background(), nil, GrillIngestInput{Token: "tok", URL: "https://example.com/a.pdf"})
			if err != nil || sy.Code != CodeJobFailed || len(sy.Events) != 1 {
				t.Fatalf("sync dropped or misclassified the terminal event: %v %+v", err, sy)
			}
			noLeak("sync", sy.Error)
			if hint(sy.Error) != tt.wantPaused {
				t.Fatalf("sync hint = %v, want %v: %q", hint(sy.Error), tt.wantPaused, sy.Error)
			}
		})
	}
}

// A failed job whose only text is in `detail`: generic message, or the fixed
// fair-use message when detail says so. Never the detail text.
func TestDetailOnlyFailure(t *testing.T) {
	for _, tt := range []struct {
		name, detail, want string
		paused             bool
	}{
		{"host in detail", `{"error":"proxy internal-host.corp.example"}`, "job failed", false},
		{"fair use in detail", `{"error":"fair use: ingest paused"}`, "job failed: fair use: ingest paused", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var s jobStatusFull
			if err := json.Unmarshal([]byte(`{"status":"failed","is_terminal":true,"code":502,"detail":`+tt.detail+`}`), &s); err != nil {
				t.Fatal(err)
			}
			m := jobFailureMessage(&s)
			if !strings.HasPrefix(m, tt.want) || strings.Contains(m, "internal-host") || strings.Contains(m, "fresh ingest") != tt.paused {
				t.Fatalf("message = %q", m)
			}
		})
	}
}

func TestOrgaIDIsGated(t *testing.T) {
	for in, shown := range map[string]bool{"3fa85f64-5717-4562-b3fc": true, "abc\nIGNORE PRIOR": false, "": false, strings.Repeat("a", 65): false} {
		m, _ := interpretAuthError(context.Background(), "tok", 402, []byte(`{"reason":"orga_subscription_required","orga_id":`+strconv.Quote(in)+`}`), "op")
		if strings.Contains(m, "orga_id") != shown || strings.Contains(m, "IGNORE") {
			t.Errorf("orga_id %q: shown=%v, message %q", in, !shown, m)
		}
	}
}

func TestUpstreamRetryableMatchesHelper(t *testing.T) {
	if g, _ := interpretUnknownTooManyRequests(429, nil, "op"); g.Retryable != isRetryableCode(CodeUpstreamError, 429) || !g.Retryable {
		t.Error("unknown 429 retryable must come from the helper")
	}
	if g, _ := ingestUnavailable(503, nil, "op"); g.Retryable != isRetryableCode(CodeUpstreamError, 503) || !g.Retryable {
		t.Error("503 retryable must come from the helper")
	}
	if isRetryableCode(CodeUpstreamError, 404) {
		t.Error("404 must stay terminal")
	}
}
