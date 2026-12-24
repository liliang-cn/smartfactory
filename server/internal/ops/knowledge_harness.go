package ops

import (
	"context"
	"errors"
	"strings"

	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"

	"smartfactory/internal/agents"
	"smartfactory/internal/athanor"
	"smartfactory/internal/auth"
	"smartfactory/internal/knowledge"
	"smartfactory/internal/mcptools"
)

func (o *Ops) KnowledgeHealth(ctx context.Context, who auth.Who, company string) (*cortexdb.GraphHealthReport, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	return o.KB.Health(ctx, company)
}

func (o *Ops) KnowledgePaths(ctx context.Context, who auth.Who, company string, names []string, opts knowledge.PathOptions) (*cortexdb.ToolSearchPathsResponse, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fail(400, "需要至少一个实体名（names）")
	}
	return o.KB.SearchPaths(ctx, company, names, opts)
}

func (o *Ops) KnowledgeExpand(ctx context.Context, who auth.Who, company string, names []string, maxHops, limit int, boundary *cortexdb.GraphBoundary) (*cortexdb.ToolExpandGraphResponse, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fail(400, "需要至少一个实体名（names）")
	}
	return o.KB.Expand(ctx, company, names, maxHops, limit, boundary)
}

func (o *Ops) KnowledgeExperiences(ctx context.Context, who auth.Who, company string, req cortexdb.ExperienceRecallRequest) (*cortexdb.ExperienceRecallResponse, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	return o.KB.RecallExperiences(ctx, company, req)
}

func (o *Ops) KnowledgeSaveExperience(ctx context.Context, who auth.Who, via, company string, exp cortexdb.AgentExperience) (*cortexdb.AgentExperience, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	if strings.TrimSpace(exp.Lesson) == "" {
		return nil, fail(400, "经验结论（lesson）不能为空")
	}
	if strings.TrimSpace(exp.TaskType) == "" {
		exp.TaskType = "general"
	}
	if strings.TrimSpace(exp.ActionTaken) == "" {
		exp.ActionTaken = "manual"
	}
	if strings.TrimSpace(exp.Outcome) == "" {
		exp.Outcome = "success"
	}
	if exp.Confidence <= 0 {
		exp.Confidence = 0.85
	}
	if exp.Provenance == "" {
		exp.Provenance = "curated"
	}
	saved, err := o.KB.SaveExperience(ctx, company, exp)
	o.Audit.Record(who, via, company, "knowledge.experience.save", exp.TaskType, exp.Lesson, err)
	return saved, err
}

func (o *Ops) KnowledgeConflictsScan(ctx context.Context, who auth.Who, company string, req cortexdb.MemoryConflictsScanRequest) (*cortexdb.MemoryConflictsScanResponse, error) {
	if err := o.kb(who, company, auth.Admin); err != nil {
		return nil, err
	}
	return o.KB.ScanConflicts(ctx, company, req)
}

func (o *Ops) KnowledgeExecutionStats(ctx context.Context, who auth.Who, company string, req cortexdb.ExecutionCostStatsRequest) (*cortexdb.ExecutionCostStatsResponse, error) {
	if err := o.kb(who, company, auth.Admin); err != nil {
		return nil, err
	}
	return o.KB.ExecutionCostStats(ctx, company, req)
}

func (o *Ops) KnowledgeExecutionAudit(ctx context.Context, who auth.Who, company string, req cortexdb.ExecutionAuditRequest) (*cortexdb.ExecutionAuditResponse, error) {
	if err := o.kb(who, company, auth.Admin); err != nil {
		return nil, err
	}
	return o.KB.ExecutionAudit(ctx, company, req)
}

func (o *Ops) OntologyExtractionSchema(ctx context.Context, who auth.Who, company string, strict bool) (map[string]any, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	s, err := o.KB.Schema(company)
	if err != nil {
		return nil, err
	}
	return athanor.ExtractionSchema(athanor.Lineage(company)+"@1", s, strict)
}

func (o *Ops) WorkflowsOverview(ctx context.Context, who auth.Who, company string) (*agents.DualGraphOverview, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	if o.Agents == nil {
		return nil, fail(503, "这台服务器没有启用助手服务")
	}
	return o.Agents.WorkflowOverview(ctx, company)
}

func (o *Ops) WorkflowInstall(ctx context.Context, who auth.Who, via, company, template string) (*cortexdb.DualGraphTemplateInstallResponse, error) {
	if err := o.kb(who, company, auth.Admin); err != nil {
		return nil, err
	}
	if o.Agents == nil {
		return nil, fail(503, "这台服务器没有启用助手服务")
	}
	res, err := o.Agents.InstallWorkflowTemplate(ctx, company, template)
	o.Audit.Record(who, via, company, "workflow.install", company, template, err)
	return res, err
}

func (o *Ops) WorkflowRun(ctx context.Context, who auth.Who, via, company, workflow string, input map[string]any) (*cortexdb.WorkflowInstance, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	if o.Agents == nil {
		return nil, fail(503, "这台服务器没有启用助手服务")
	}
	if !o.Agents.Ready() {
		return nil, fail(503, "%s", agents.ErrNoModel)
	}
	inst, err := o.Agents.RunWorkflow(ctx, company, workflow, input, who)
	o.Audit.Record(who, via, company, "workflow.run", workflow, inst.ID, err)
	if err != nil {
		if errors.Is(err, agents.ErrNoModel) {
			return nil, fail(503, "%s", err.Error())
		}
		return nil, err
	}
	return &inst, nil
}

func (o *Ops) WorkflowGet(ctx context.Context, who auth.Who, company, id string) (*cortexdb.WorkflowInstance, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	if o.Agents == nil {
		return nil, fail(503, "这台服务器没有启用助手服务")
	}
	inst, err := o.Agents.GetWorkflowInstance(ctx, company, id)
	if err != nil {
		return nil, err
	}
	return &inst, nil
}

func (o *Ops) WorkflowFork(ctx context.Context, who auth.Who, via, company string, req cortexdb.WorkflowForkRequest) (*cortexdb.WorkflowInstance, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	if o.Agents == nil {
		return nil, fail(503, "这台服务器没有启用助手服务")
	}
	inst, err := o.Agents.ForkWorkflow(ctx, company, req, who)
	o.Audit.Record(who, via, company, "workflow.fork", req.SourceInstanceID, inst.ID, err)
	if err != nil {
		return nil, err
	}
	return &inst, nil
}

func (o *Ops) WorkflowPlanChain(ctx context.Context, who auth.Who, company string, req cortexdb.CapabilityPlanChainRequest) (*cortexdb.CapabilityPlanChainResponse, error) {
	if err := o.kb(who, company, auth.Member); err != nil {
		return nil, err
	}
	if o.Agents == nil {
		return nil, fail(503, "这台服务器没有启用助手服务")
	}
	return o.Agents.PlanToolChain(ctx, company, req)
}

// KnowledgeHarnessTools exposes CortexDB graph reasoning, experiences, and Dual-Graph workflows to MCP.
func (o *Ops) KnowledgeHarnessTools() mcptools.KnowledgeHarness {
	h := mcptools.KnowledgeHarness{
		Health:            o.KnowledgeHealth,
		Paths:             o.KnowledgePaths,
		Expand:            o.KnowledgeExpand,
		RecallExperiences: o.KnowledgeExperiences,
		SaveExperience:    o.KnowledgeSaveExperience,
	}
	if o.Agents != nil {
		h.WorkflowsOverview = func(ctx context.Context, who auth.Who, company string) (any, error) {
			return o.WorkflowsOverview(ctx, who, company)
		}
		h.WorkflowRun = o.WorkflowRun
		h.WorkflowGet = o.WorkflowGet
		h.WorkflowPlanChain = o.WorkflowPlanChain
	}
	return h
}
