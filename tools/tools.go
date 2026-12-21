package tools

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Register adds all index4.ai tools to the MCP server.
func Register(server *mcp.Server) {
	mcp.AddTool(server, grillExplainTool, GrillExplain)
	mcp.AddTool(server, grillIngestTool, GrillIngest)
	mcp.AddTool(server, grillIngestSyncTool, GrillIngestSync)
	mcp.AddTool(server, ingestUploadURLTool, IngestUploadURL)
	mcp.AddTool(server, ingestBatchTool, IngestBatch)
	mcp.AddTool(server, grillIngestResumeTool, GrillIngestResume)
	mcp.AddTool(server, grillJobsStatusTool, GrillJobsStatus)
	mcp.AddTool(server, grillSearchTool, GrillSearch)
	mcp.AddTool(server, grillDocsListTool, GrillDocsList)
	mcp.AddTool(server, grillAttributesTool, GrillAttributes)
	mcp.AddTool(server, grillProjectsTool, GrillProjects)
	// TODO: enable once the client library implements the underlying methods
	// mcp.AddTool(server, grillDocsDeleteTool, GrillDocsDelete)
}

// boolPtr returns a pointer to b, for the optional *bool tool-annotation hints
// (DestructiveHint, OpenWorldHint) where nil means "unset / use spec default".
func boolPtr(b bool) *bool { return &b }
