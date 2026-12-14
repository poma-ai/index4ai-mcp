package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/poma-ai/index4ai-mcp/tools"
)

// TestCrossOriginProtection covers the header shapes real clients send. The
// rows that matter most are the allowed ones: a non-browser MCP client sends
// neither Sec-Fetch-Site nor Origin.
func TestCrossOriginProtection(t *testing.T) {
	const host = "mcp.example.com"

	tests := []struct {
		name    string
		trusted string
		method  string
		headers map[string]string
		allowed bool
	}{
		{name: "non-browser client sends neither header", method: "POST", allowed: true},
		{name: "same-origin", method: "POST", headers: map[string]string{"Sec-Fetch-Site": "same-origin"}, allowed: true},
		{name: "direct navigation", method: "POST", headers: map[string]string{"Sec-Fetch-Site": "none"}, allowed: true},
		{name: "old browser, Origin matches Host", method: "POST", headers: map[string]string{"Origin": "https://" + host}, allowed: true},
		{name: "GET is a safe method", method: "GET", headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, allowed: true},
		{name: "OPTIONS is a safe method", method: "OPTIONS", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, allowed: true},

		{name: "cross-site is blocked", method: "POST", headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, allowed: false},
		{name: "sibling subdomain is cross-origin", method: "POST", headers: map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://console.example.com"}, allowed: false},
		{name: "old browser, Origin differs from Host", method: "POST", headers: map[string]string{"Origin": "https://evil.example"}, allowed: false},

		{
			name:    "a trusted origin is allowed cross-site",
			trusted: "https://console.example.com",
			method:  "POST",
			headers: map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://console.example.com"},
			allowed: true,
		},
		{
			name:    "trusting one origin does not trust another",
			trusted: "https://console.example.com",
			method:  "POST",
			headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"},
			allowed: false,
		},
		{
			name:    "a list is parsed, with spaces and empty entries tolerated",
			trusted: " https://a.example.com , , https://console.example.com ",
			method:  "POST",
			headers: map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://console.example.com"},
			allowed: true,
		},
		{
			name:    "an invalid entry is skipped without dropping the valid ones",
			trusted: "not a url,https://console.example.com",
			method:  "POST",
			headers: map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://console.example.com"},
			allowed: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var reached bool
			h := crossOriginProtection(tt.trusted).Handler(
				http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))

			req := httptest.NewRequest(tt.method, "https://"+host+"/", nil)
			req.Host = host
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if reached != tt.allowed {
				t.Errorf("reached handler = %v, want %v (status %d)", reached, tt.allowed, rec.Code)
			}
			if !tt.allowed && rec.Code != http.StatusForbidden {
				t.Errorf("status = %d, want %d", rec.Code, http.StatusForbidden)
			}
		})
	}
}

// TestCrossOriginProtectionEmptyEnv is the default deployment: no trusted
// origins configured, non-browser clients still work.
func TestCrossOriginProtectionEmptyEnv(t *testing.T) {
	for _, trusted := range []string{"", "   ", ",", " , "} {
		var reached bool
		h := crossOriginProtection(trusted).Handler(
			http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
		req := httptest.NewRequest("POST", "https://mcp.example.com/", nil)
		h.ServeHTTP(httptest.NewRecorder(), req)
		if !reached {
			t.Errorf("trusted=%q blocked a non-browser request", trusted)
		}
	}
}

// TestLoggingMiddlewareFlushes guards the SSE path: the SDK flushes through
// http.ResponseController, which needs the wrapper to Unwrap. If it cannot, the
// subscriptions/listen ack stays buffered and clients stall on connect.
func TestLoggingMiddlewareFlushes(t *testing.T) {
	rec := httptest.NewRecorder()
	loggingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("event: message\n\n")) //nolint:errcheck
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Fatalf("Flush through loggingMiddleware: %v", err)
		}
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if !rec.Flushed {
		t.Fatal("response was not flushed")
	}
}

// tools/list must carry the cache hints.
func TestToolsListIsCacheable(t *testing.T) {
	ctx := context.Background()
	server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, &mcp.ServerOptions{SetCacheable: setCacheable})
	tools.Register(server)
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.TTLMs != 600000 || res.CacheScope != "private" {
		t.Fatalf("tools/list ttlMs=%d cacheScope=%q, want 600000 private", res.TTLMs, res.CacheScope)
	}
}

func TestLoggingMiddlewareRecordsMcpHeaders(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	h := loggingMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "index4ai_search")
	h.ServeHTTP(httptest.NewRecorder(), req)

	out := buf.String()
	if !strings.Contains(out, "mcp_method=tools/call") || !strings.Contains(out, "mcp_name=index4ai_search") {
		t.Fatalf("log line missing MCP headers: %s", out)
	}
}

func TestHeaderForLogBoundsLengthAndUTF8(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Mcp-Name", strings.Repeat("a", 500))
	if got := headerForLog(req, "Mcp-Name"); len(got) != 128 {
		t.Fatalf("len=%d, want 128", len(got))
	}
	req.Header.Set("Mcp-Name", "ok\xff")
	if got := headerForLog(req, "Mcp-Name"); got != "ok?" {
		t.Fatalf("got %q", got)
	}
}
