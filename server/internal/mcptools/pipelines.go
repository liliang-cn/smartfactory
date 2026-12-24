package mcptools

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"smartfactory/internal/auth"
)

// PipelineTools connects CDC sync and time-series automation to the MCP server.
type PipelineTools struct {
	Overview        func(ctx context.Context, who auth.Who, company string) (any, error)
	SyncCDC         func(ctx context.Context, who auth.Who, company, id string) (any, error)
	RunSeriesDigest func(ctx context.Context, who auth.Who, company string) (any, error)
	CDCTables       func(ctx context.Context, who auth.Who, company string) (any, error)
	CDCQuerySQL     func(ctx context.Context, who auth.Who, company, query string, limit int) (any, error)
}

type pipeCompanyIn struct {
	Company string `json:"company" jsonschema:"company id"`
}

type pipeSyncIn struct {
	Company string `json:"company" jsonschema:"company id"`
	ID      string `json:"id" jsonschema:"CDC pipeline id"`
}

type pipeQuerySQLIn struct {
	Company string `json:"company" jsonschema:"company id"`
	SQL     string `json:"sql" jsonschema:"read-only SQLite SELECT query over imported CDC tables"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max rows to return (default 100, max 1000)"`
}

// AddPipelines registers CDC and time-series pipeline tools on s.
func AddPipelines(s *mcp.Server, p PipelineTools) {
	if p.Overview != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "pipelines_overview",
			Description: "Inspect a company's database CDC sync pipelines (Postgres logical replication, MySQL binlog, or scheduled incremental polling, with checkpoints and event counts) and time-series automation (scheduled digests and real-time anomaly/violation triggers).",
		}, guard(auth.Member, func(in pipeCompanyIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in pipeCompanyIn) (*mcp.CallToolResult, any, error) {
				v, err := p.Overview(ctx, who(req), in.Company)
				return nil, v, err
			}))
	}
	if p.SyncCDC != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "cdc_sync_now",
			Description: "Run one immediate incremental CDC sync pass for a signed database pipeline (or ensure a realtime pipeline is running).",
		}, guard(auth.Operator, func(in pipeSyncIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in pipeSyncIn) (*mcp.CallToolResult, any, error) {
				v, err := p.SyncCDC(ctx, who(req), in.Company, in.ID)
				return nil, v, err
			}))
	}
	if p.RunSeriesDigest != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "series_digest_now",
			Description: "Summarize real equipment time-series downtime, anomalies, and ontology violations over the configured window and save the digest into the company's knowledge base.",
		}, guard(auth.Operator, func(in pipeCompanyIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in pipeCompanyIn) (*mcp.CallToolResult, any, error) {
				v, err := p.RunSeriesDigest(ctx, who(req), in.Company)
				return nil, v, err
			}))
	}
	if p.CDCTables != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "cdc_tables",
			Description: "List all typed SQLite tables synced by CDC pipelines into the company's CortexDB store, including column names, types, and row counts.",
		}, guard(auth.Member, func(in pipeCompanyIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in pipeCompanyIn) (*mcp.CallToolResult, any, error) {
				v, err := p.CDCTables(ctx, who(req), in.Company)
				return nil, v, err
			}))
	}
	if p.CDCQuerySQL != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "cdc_query_sql",
			Description: "Run a read-only SQLite SELECT query (including COUNT, SUM, AVG, GROUP BY, JOIN) over the company's CDC imported tables. Only masked/permitted columns are stored; internal CortexDB tables cannot be accessed.",
		}, guard(auth.Member, func(in pipeQuerySQLIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in pipeQuerySQLIn) (*mcp.CallToolResult, any, error) {
				v, err := p.CDCQuerySQL(ctx, who(req), in.Company, in.SQL, in.Limit)
				return nil, v, err
			}))
	}
}
