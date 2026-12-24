package mcptools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"smartfactory/internal/auth"
)

// OpTool adapts an ops.Op (declared once with its JSON schema and permission checks) into an MCP tool.
type OpTool struct {
	Name        string
	Description string
	Schema      any
	Call        func(ctx context.Context, who auth.Who, raw json.RawMessage) (any, error)
}

// AddOps registers generic console operations (such as custom company-defined record types and records)
// on the MCP server, enforcing the same authentication, company scope, validation, and audit rules.
func AddOps(s *mcp.Server, list []OpTool) {
	for _, op := range list {
		op := op
		schema := op.Schema
		if schema == nil {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		s.AddTool(&mcp.Tool{
			Name:        op.Name,
			Description: op.Description,
			InputSchema: schema,
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			w := who(req)
			if w.Role.Rank() < auth.Member {
				return opError(fmt.Errorf("this needs a member token; yours is %s", w.Role)), nil
			}
			var raw json.RawMessage
			if req != nil && req.Params != nil {
				raw = req.Params.Arguments
			}
			v, err := op.Call(ctx, w, raw)
			if err != nil {
				return opError(err), nil
			}
			b, err := json.Marshal(v)
			if err != nil {
				return opError(err), nil
			}
			res := &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
			}
			if bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) {
				res.StructuredContent = json.RawMessage(b)
			}
			return res, nil
		})
	}
}

func opError(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
	}
}
