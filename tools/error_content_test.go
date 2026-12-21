package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// callThroughSession calls a registered tool over an in-memory MCP session. Direct handler calls cannot
// see what the SDK does with a result on the wire (it drops the output of an IsError result).
func callThroughSession(t *testing.T, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	ctx := context.Background()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	Register(server)
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Every tool error must reach the client with its code, retryable flag and message.
func TestToolErrorsReachTheClientAsText(t *testing.T) {
	for _, name := range []string{"index4ai_ingest", "index4ai_ingest_sync", "index4ai_search", "index4ai_docs_list", "index4ai_attributes", "index4ai_jobs_status", "index4ai_ingest_upload_url"} {
		t.Run(name, func(t *testing.T) {
			args := map[string]any{"query": "q", "job_ids": []string{"j"}, "filename": "a.pdf", "size_bytes": 10} // no token anywhere: missing_token
			res := callThroughSession(t, name, args)
			if !res.IsError || len(res.Content) != 1 {
				t.Fatalf("IsError=%v content=%v, want one text block", res.IsError, res.Content)
			}
			tc, ok := res.Content[0].(*mcp.TextContent)
			if !ok {
				t.Fatalf("content[0] is %T", res.Content[0])
			}
			var got GrillError
			if err := json.Unmarshal([]byte(tc.Text), &got); err != nil || got.Code != CodeMissingToken || got.Error == "" {
				t.Fatalf("text %q -> %+v, %v", tc.Text, got, err)
			}
		})
	}
}

// A successful result keeps its structured output and is not touched.
func TestToolSuccessKeepsStructuredContent(t *testing.T) {
	res := callThroughSession(t, "index4ai_explain", map[string]any{})
	if res.IsError || res.StructuredContent == nil {
		t.Fatalf("IsError=%v structured=%v", res.IsError, res.StructuredContent)
	}
}

// retryable and retry_after_seconds survive the trip, not only code and error.
func TestToolErrorKeepsRetryMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"reason":"fair_use_ingest_stopped","retry_after_seconds":30}`))
	}))
	defer srv.Close()
	t.Setenv("POMA_API_BASE_URL", srv.URL)
	res := callThroughSession(t, "index4ai_ingest", map[string]any{"token": "tok", "url": "https://example.com/a.pdf"})
	if !res.IsError || len(res.Content) != 1 {
		t.Fatalf("IsError=%v content=%v", res.IsError, res.Content)
	}
	var got GrillError
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &got); err != nil ||
		got.Code != CodeFairUseIngestStopped || !got.Retryable || got.RetryAfterSeconds != 30 {
		t.Fatalf("got %+v, %v", got, err)
	}
}
