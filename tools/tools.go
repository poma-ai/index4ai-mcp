package tools

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Register adds all index4.ai tools to the MCP server.
func Register(server *mcp.Server) {
	addTool(server, grillExplainTool, GrillExplain)
	addTool(server, grillIngestTool, GrillIngest)
	addTool(server, grillIngestSyncTool, GrillIngestSync)
	addTool(server, ingestUploadURLTool, IngestUploadURL)
	addTool(server, ingestBatchTool, IngestBatch)
	addTool(server, grillIngestResumeTool, GrillIngestResume)
	addTool(server, grillJobsStatusTool, GrillJobsStatus)
	addTool(server, grillSearchTool, GrillSearch)
	addTool(server, grillDocsListTool, GrillDocsList)
	addTool(server, grillAttributesTool, GrillAttributes)
	addTool(server, grillProjectsTool, GrillProjects)
	// TODO: enable once the client library implements the underlying methods
	// addTool(server, grillDocsDeleteTool, GrillDocsDelete)
}

// addTool registers a typed tool whose error results carry the output as text.
//
// go-sdk v1.9.0 and later skip StructuredContent and the text fallback when a handler returns
// IsError (server.go: "out is not a tool result then"), so the error, code, retryable and
// retry_after_seconds fields the handlers build reached clients as {"content":[],"isError":true}.
// v1.8.0 still filled them. The SDK leaves a non-empty Content alone, so an error result gets the
// output JSON as a TextContent block here, in one place for every tool. Pinning the SDK back is not
// needed and v1.9.1 is the newest release.
func addTool[In, Out any](server *mcp.Server, tool *mcp.Tool, h mcp.ToolHandlerFor[In, Out]) {
	mcp.AddTool(server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		res, out, err := h(ctx, req, in)
		if err == nil && res != nil && res.IsError && len(res.Content) == 0 {
			if b, merr := json.Marshal(out); merr == nil {
				res.Content = []mcp.Content{&mcp.TextContent{Text: string(b)}}
			}
		}
		return res, out, err
	})
}

// boolPtr returns a pointer to b, for the optional *bool tool-annotation hints
// (DestructiveHint, OpenWorldHint) where nil means "unset / use spec default".
func boolPtr(b bool) *bool { return &b }
