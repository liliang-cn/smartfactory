package mcptools

import (
	"context"
	"fmt"

	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"smartfactory/internal/auth"
	"smartfactory/internal/knowledge"
)

// KnowledgeHarness exposes CortexDB v2.180+ graph reasoning, operational experience memory,
// and Dual-Graph workflow operations over MCP with the same permission checks as the console.
type KnowledgeHarness struct {
	Health            func(ctx context.Context, who auth.Who, company string) (*cortexdb.GraphHealthReport, error)
	Paths             func(ctx context.Context, who auth.Who, company string, names []string, opts knowledge.PathOptions) (*cortexdb.ToolSearchPathsResponse, error)
	Expand            func(ctx context.Context, who auth.Who, company string, names []string, maxHops, limit int, boundary *cortexdb.GraphBoundary) (*cortexdb.ToolExpandGraphResponse, error)
	RecallExperiences func(ctx context.Context, who auth.Who, company string, req cortexdb.ExperienceRecallRequest) (*cortexdb.ExperienceRecallResponse, error)
	SaveExperience    func(ctx context.Context, who auth.Who, via, company string, exp cortexdb.AgentExperience) (*cortexdb.AgentExperience, error)

	WorkflowsOverview func(ctx context.Context, who auth.Who, company string) (any, error)
	WorkflowRun       func(ctx context.Context, who auth.Who, via, company, workflow string, input map[string]any) (*cortexdb.WorkflowInstance, error)
	WorkflowGet       func(ctx context.Context, who auth.Who, company, id string) (*cortexdb.WorkflowInstance, error)
	WorkflowPlanChain func(ctx context.Context, who auth.Who, company string, req cortexdb.CapabilityPlanChainRequest) (*cortexdb.CapabilityPlanChainResponse, error)
}

type kbPathsIn struct {
	Company     string   `json:"company" jsonschema:"company id"`
	Names       []string `json:"names" jsonschema:"two or more entity names (stations, machines, lines, products, customers, orders) to trace paths between, or one seed entity"`
	MaxDepth    int      `json:"max_depth,omitempty" jsonschema:"maximum hops (default 4, max 6)"`
	ScoringMode string   `json:"scoring_mode,omitempty" jsonschema:"flow (default, hub-diluted) or standard"`
	MaxPaths    int      `json:"max_paths,omitempty" jsonschema:"maximum paths to return (default 10, max 30)"`
	WithText    bool     `json:"with_text,omitempty" jsonschema:"include passage text along matched paths"`
}

type kbExpandIn struct {
	Company          string   `json:"company" jsonschema:"company id"`
	Names            []string `json:"names" jsonschema:"seed entity names"`
	MaxHops          int      `json:"max_hops,omitempty" jsonschema:"maximum expansion hops (default 2, max 4)"`
	Limit            int      `json:"limit,omitempty" jsonschema:"maximum nodes to return (default 40, max 100)"`
	StopNodeTypes    []string `json:"stop_node_types,omitempty" jsonschema:"stop traversing past these node types (e.g. company, plant)"`
	ExcludeNodeTypes []string `json:"exclude_node_types,omitempty" jsonschema:"exclude these node types from traversal (e.g. check, command)"`
	Since            string   `json:"since,omitempty" jsonschema:"only traverse edges valid from this date/timestamp (YYYY-MM-DD or RFC3339)"`
	Until            string   `json:"until,omitempty" jsonschema:"only traverse edges valid until this date/timestamp (YYYY-MM-DD or RFC3339)"`
}

type kbCompanyIn struct {
	Company string `json:"company" jsonschema:"company id"`
}

type expRecallIn struct {
	Company  string `json:"company" jsonschema:"company id"`
	Query    string `json:"query" jsonschema:"symptom, machine, process or question to match against saved operational lessons"`
	TaskType string `json:"task_type,omitempty" jsonschema:"optional category filter such as anomaly_triage, tuning, after_sales"`
	Limit    int    `json:"limit,omitempty" jsonschema:"maximum lessons to return (default 5, max 20)"`
}

type expSaveIn struct {
	Company        string  `json:"company" jsonschema:"company id"`
	TaskType       string  `json:"task_type" jsonschema:"category such as anomaly_triage, tuning, maintenance, after_sales"`
	ActionTaken    string  `json:"action_taken" jsonschema:"action taken on the floor or in config"`
	Outcome        string  `json:"outcome" jsonschema:"success, partial, or failure"`
	Lesson         string  `json:"lesson" jsonschema:"reusable takeaway for future triage or tuning"`
	ContextSummary string  `json:"context_summary,omitempty" jsonschema:"applicable machine, line, or conditions"`
	Confidence     float64 `json:"confidence,omitempty" jsonschema:"confidence in (0, 1], default 0.85"`
}

type wfRunIn struct {
	Company  string         `json:"company" jsonschema:"company id"`
	Workflow string         `json:"workflow,omitempty" jsonschema:"workflow id: factory_triage (default), factory_impact, or an installed template"`
	Input    map[string]any `json:"input" jsonschema:"workflow input object (e.g. {asset, symptom} for factory_triage; {target, change} for factory_impact)"`
}

type wfGetIn struct {
	Company string `json:"company" jsonschema:"company id"`
	ID      string `json:"id" jsonschema:"workflow instance id"`
}

type wfPlanChainIn struct {
	Company                 string   `json:"company" jsonschema:"company id"`
	TargetTool              string   `json:"target_tool,omitempty" jsonschema:"final tool name to satisfy (provide target_tool or target_type)"`
	TargetType              string   `json:"target_type,omitempty" jsonschema:"desired output semantic DataType (e.g. ImpactPaths, MachineTelemetryList, ProductionOrderList)"`
	AvailableTypes          []string `json:"available_types,omitempty" jsonschema:"semantic DataTypes already held (e.g. FactoryEntityName, SearchQuery)"`
	MaxDepth                int      `json:"max_depth,omitempty" jsonschema:"maximum chain depth (default 5, max 10)"`
	MinTrust                float64  `json:"min_trust,omitempty" jsonschema:"minimum trust score in [0, 1]"`
	ExcludeApprovalRequired bool     `json:"exclude_approval_required,omitempty" jsonschema:"omit capabilities requiring human approval"`
}

// AddKnowledgeHarness registers graph-path tracing, boundary expansion, graph health diagnostics,
// experience memory, and Dual-Graph workflow tools on the MCP server.
func AddKnowledgeHarness(s *mcp.Server, h KnowledgeHarness) {
	if h.Health != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "knowledge_health",
			Description: "Diagnostics for a company's knowledge graph (CortexDB GraphHealth): ontology coverage, freshness, recall latency, growth, degree distribution, and alerts.",
		}, guard(auth.Member, func(in kbCompanyIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in kbCompanyIn) (*mcp.CallToolResult, *cortexdb.GraphHealthReport, error) {
				rep, err := h.Health(ctx, who(req), in.Company)
				return nil, rep, err
			}))
	}

	if h.Paths != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "knowledge_paths",
			Description: "Trace multi-hop impact paths in a company's knowledge graph using flow-scored resource-allocation pruning (hub dilution) to find how stations, machines, lines, products, customers, suppliers, and orders connect.",
		}, guard(auth.Member, func(in kbPathsIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in kbPathsIn) (*mcp.CallToolResult, *cortexdb.ToolSearchPathsResponse, error) {
				if len(in.Names) == 0 {
					return nil, nil, fmt.Errorf("names requires at least one entity name")
				}
				maxDepth := in.MaxDepth
				if maxDepth <= 0 {
					maxDepth = 4
				}
				maxPaths := in.MaxPaths
				if maxPaths <= 0 {
					maxPaths = 10
				}
				res, err := h.Paths(ctx, who(req), in.Company, in.Names, knowledge.PathOptions{
					MaxDepth:    min(maxDepth, 6),
					ScoringMode: in.ScoringMode,
					MaxPaths:    min(maxPaths, 30),
					WithText:    in.WithText,
				})
				return nil, res, err
			}))
	}

	if h.Expand != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "knowledge_expand",
			Description: "Expand a contextual subgraph around seed entities bounded by node-type stops, exclusions, and time windows (excluding noisy co_occurs edges by default).",
		}, guard(auth.Member, func(in kbExpandIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in kbExpandIn) (*mcp.CallToolResult, *cortexdb.ToolExpandGraphResponse, error) {
				if len(in.Names) == 0 {
					return nil, nil, fmt.Errorf("names requires at least one entity name")
				}
				hops := in.MaxHops
				if hops <= 0 {
					hops = 2
				}
				limit := in.Limit
				if limit <= 0 {
					limit = 40
				}
				var bd *cortexdb.GraphBoundary
				if len(in.StopNodeTypes) > 0 || len(in.ExcludeNodeTypes) > 0 || in.Since != "" || in.Until != "" {
					bd = &cortexdb.GraphBoundary{
						StopNodeTypes:    in.StopNodeTypes,
						ExcludeNodeTypes: in.ExcludeNodeTypes,
						Since:            in.Since,
						Until:            in.Until,
					}
				}
				res, err := h.Expand(ctx, who(req), in.Company, in.Names, min(hops, 4), min(limit, 100), bd)
				return nil, res, err
			}))
	}

	if h.RecallExperiences != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "experience_recall",
			Description: "Recall operational lessons saved in a company's vertical knowledge graph (troubleshooting, process tuning, maintenance, after-sales), ranked by relevance, confidence, and recency decay.",
		}, guard(auth.Member, func(in expRecallIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in expRecallIn) (*mcp.CallToolResult, *cortexdb.ExperienceRecallResponse, error) {
				limit := in.Limit
				if limit <= 0 {
					limit = 5
				}
				res, err := h.RecallExperiences(ctx, who(req), in.Company, cortexdb.ExperienceRecallRequest{
					Query:    in.Query,
					TaskType: in.TaskType,
					TopK:     min(limit, 20),
				})
				return nil, res, err
			}))
	}

	if h.SaveExperience != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "experience_save",
			Description: "Save a verified operational lesson (troubleshooting, process tuning, maintenance) to a company's experience graph so future agents and operators can recall it.",
		}, guard(auth.Member, func(in expSaveIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in expSaveIn) (*mcp.CallToolResult, *cortexdb.AgentExperience, error) {
				res, err := h.SaveExperience(ctx, who(req), "mcp", in.Company, cortexdb.AgentExperience{
					TaskType:       in.TaskType,
					ActionTaken:    in.ActionTaken,
					ContextSummary: in.ContextSummary,
					Outcome:        in.Outcome,
					Lesson:         in.Lesson,
					Confidence:     in.Confidence,
					Provenance:     "curated",
				})
				return nil, res, err
			}))
	}

	if h.WorkflowsOverview != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "workflow_overview",
			Description: "List a company's Dual-Graph workflows (factory_triage, factory_impact, starter templates), recent workflow instances, projected capabilities, composite suggestions, and execution cost stats.",
		}, guard(auth.Member, func(in kbCompanyIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in kbCompanyIn) (*mcp.CallToolResult, any, error) {
				res, err := h.WorkflowsOverview(ctx, who(req), in.Company)
				return nil, res, err
			}))
	}

	if h.WorkflowRun != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "workflow_run",
			Description: "Run a Dual-Graph workflow (e.g. factory_triage for equipment anomaly diagnosis or factory_impact for change impact assessment) with deterministic graph fact verification. Requires a configured LLM on the server.",
		}, guard(auth.Member, func(in wfRunIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in wfRunIn) (*mcp.CallToolResult, *cortexdb.WorkflowInstance, error) {
				res, err := h.WorkflowRun(ctx, who(req), "mcp", in.Company, in.Workflow, in.Input)
				return nil, res, err
			}))
	}

	if h.WorkflowGet != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "workflow_get",
			Description: "Inspect a Dual-Graph workflow instance by id, including status, node outputs, verification checks, and rework attempts.",
		}, guard(auth.Member, func(in wfGetIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in wfGetIn) (*mcp.CallToolResult, *cortexdb.WorkflowInstance, error) {
				res, err := h.WorkflowGet(ctx, who(req), in.Company, in.ID)
				return nil, res, err
			}))
	}

	if h.WorkflowPlanChain != nil {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "workflow_plan_chain",
			Description: "Plan a trust-preferred multi-step tool chain across a company's projected Dual-Graph capabilities.",
		}, guard(auth.Member, func(in wfPlanChainIn) string { return in.Company },
			func(ctx context.Context, req *mcp.CallToolRequest, in wfPlanChainIn) (*mcp.CallToolResult, *cortexdb.CapabilityPlanChainResponse, error) {
				maxDepth := in.MaxDepth
				if maxDepth <= 0 {
					maxDepth = 5
				}
				res, err := h.WorkflowPlanChain(ctx, who(req), in.Company, cortexdb.CapabilityPlanChainRequest{
					TargetTool:              in.TargetTool,
					TargetType:              in.TargetType,
					AvailableTypes:          in.AvailableTypes,
					MaxDepth:                min(maxDepth, 10),
					MinTrust:                in.MinTrust,
					ExcludeApprovalRequired: in.ExcludeApprovalRequired,
				})
				return nil, res, err
			}))
	}
}
