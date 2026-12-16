package knowledge

import (
	"context"
	"slices"
	"strings"

	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"
)

// DB returns the underlying CortexDB instance for company so execution observers,
// dual-graph workflows, experience memory, and live views share the same store.
func (b *Base) DB(company string) (*cortexdb.DB, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	return c.db, nil
}

// PathOptions configures flow-scored multi-hop path retrieval (CortexDB v2.183.0).
type PathOptions struct {
	MaxDepth      int      `json:"max_depth,omitempty"`
	Direction     string   `json:"direction,omitempty"`
	EdgeTypes     []string `json:"edge_types,omitempty"`
	ScoringMode   string   `json:"scoring_mode,omitempty"`
	Alpha         float64  `json:"alpha,omitempty"`
	FlowThreshold float64  `json:"flow_threshold,omitempty"`
	Order         string   `json:"order,omitempty"`
	MaxPaths      int      `json:"max_paths,omitempty"`
	WithText      bool     `json:"with_text,omitempty"`
}

// SearchPaths finds scored multi-hop paths between (or from) the named entities using
// CortexDB's flow-scored resource-allocation pruning (hub dilution) by default.
func (b *Base) SearchPaths(ctx context.Context, company string, names []string, opts PathOptions) (*cortexdb.ToolSearchPathsResponse, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	resolved := b.resolveNames(company, names)
	mode := strings.TrimSpace(opts.ScoringMode)
	if mode == "" {
		mode = "flow"
	}
	req := cortexdb.ToolSearchPathsRequest{
		EntityNames:   resolved,
		MaxDepth:      opts.MaxDepth,
		Direction:     opts.Direction,
		EdgeTypes:     opts.EdgeTypes,
		ScoringMode:   mode,
		Alpha:         opts.Alpha,
		FlowThreshold: opts.FlowThreshold,
		Order:         opts.Order,
		MaxPaths:      opts.MaxPaths,
		WithText:      opts.WithText,
	}
	if req.MaxDepth <= 0 {
		req.MaxDepth = 4
	}
	if req.MaxPaths <= 0 {
		req.MaxPaths = 10
	}
	res, err := c.db.SearchPaths(ctx, req)
	if err != nil {
		return nil, err
	}
	litNames := slices.Clone(resolved)
	for _, p := range res.Paths {
		litNames = append(litNames, p.From, p.To)
		for _, e := range p.Edges {
			litNames = append(litNames, e.From, e.To)
		}
	}
	b.observe(company, "search_paths", strings.Join(resolved, " → "), uniq(litNames))
	return res, nil
}

// Expand expands a contextual subgraph around names bounded by GraphBoundary
// (CortexDB v2.181.0), excluding noisy co_occurs edges unless explicitly overridden.
func (b *Base) Expand(ctx context.Context, company string, names []string, maxHops, limit int, boundary *cortexdb.GraphBoundary) (*cortexdb.ToolExpandGraphResponse, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	resolved := b.resolveNames(company, names)
	nodeIDs := make([]string, 0, len(resolved))
	for _, n := range resolved {
		if id := cortexdb.EntityNodeID(n); id != "" && !slices.Contains(nodeIDs, id) {
			nodeIDs = append(nodeIDs, id)
		}
	}
	var bd cortexdb.GraphBoundary
	if boundary != nil {
		bd = *boundary
		bd.StopNodeTypes = slices.Clone(boundary.StopNodeTypes)
		bd.ExcludeNodeTypes = slices.Clone(boundary.ExcludeNodeTypes)
		bd.ExcludeEdgeTypes = slices.Clone(boundary.ExcludeEdgeTypes)
	}
	if !slices.Contains(bd.ExcludeEdgeTypes, "co_occurs") {
		bd.ExcludeEdgeTypes = append(bd.ExcludeEdgeTypes, "co_occurs")
	}
	if maxHops <= 0 {
		maxHops = 2
	}
	if limit <= 0 {
		limit = 40
	}
	res, err := c.db.GraphRAGTools().ExpandGraph(ctx, cortexdb.ToolExpandGraphRequest{
		NodeIDs:  nodeIDs,
		MaxHops:  maxHops,
		Limit:    limit,
		Boundary: &bd,
	})
	if err != nil {
		return nil, err
	}
	litNames := slices.Clone(resolved)
	for _, n := range res.Nodes {
		if name, _ := n.Properties["name"].(string); name != "" {
			litNames = append(litNames, name)
		} else if n.Content != "" {
			litNames = append(litNames, n.Content)
		}
	}
	b.observe(company, "expand_graph", strings.Join(resolved, ", "), uniq(litNames))
	return res, nil
}

// Health returns CortexDB v2.183.0 GraphHealth diagnostics (ontology coverage,
// freshness, recall latency, growth, degree, and alerts) for company.
func (b *Base) Health(ctx context.Context, company string) (*cortexdb.GraphHealthReport, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	return c.db.GraphHealth(ctx, cortexdb.GraphHealthOptions{})
}

// SaveExperience stores an action-level operational lesson in the company's
// CortexDB vertical graph (CortexDB v2.183.0).
func (b *Base) SaveExperience(ctx context.Context, company string, exp cortexdb.AgentExperience) (*cortexdb.AgentExperience, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.db.SaveExperience(ctx, exp)
}

// RecallExperiences retrieves operational lessons ranked by relevance, confidence,
// and exponential recency half-life decay (CortexDB v2.183.0).
func (b *Base) RecallExperiences(ctx context.Context, company string, req cortexdb.ExperienceRecallRequest) (*cortexdb.ExperienceRecallResponse, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	return c.db.RecallExperiences(ctx, req)
}

// ScanConflicts runs CortexDB v2.180.0 memory conflict detection on company's brain.
func (b *Base) ScanConflicts(ctx context.Context, company string, req cortexdb.MemoryConflictsScanRequest) (*cortexdb.MemoryConflictsScanResponse, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	return c.db.ScanMemoryConflicts(ctx, req)
}

// ExecutionCostStats returns cost-per-success and latency percentiles across
// recorded assistant and workflow runs in company's CortexDB (v2.183.0).
func (b *Base) ExecutionCostStats(ctx context.Context, company string, req cortexdb.ExecutionCostStatsRequest) (*cortexdb.ExecutionCostStatsResponse, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	return c.db.ExecutionCostStats(ctx, req)
}

// ExecutionAudit queries execution graph steps by governance metadata (v2.183.0).
func (b *Base) ExecutionAudit(ctx context.Context, company string, req cortexdb.ExecutionAuditRequest) (*cortexdb.ExecutionAuditResponse, error) {
	c, err := b.open(company)
	if err != nil {
		return nil, err
	}
	return c.db.AuditExecutionGovernance(ctx, req)
}

func (b *Base) resolveNames(company string, names []string) []string {
	out := make([]string, 0, len(names))
	for _, raw := range names {
		n := strings.TrimSpace(raw)
		if n == "" {
			continue
		}
		if ls := b.Resolve(company, n); len(ls) == 1 {
			n = ls[0].Name
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
