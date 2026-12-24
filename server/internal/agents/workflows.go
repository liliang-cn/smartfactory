package agents

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/liliang-cn/agent-go/v3/pkg/cortexbridge"
	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"

	"smartfactory/internal/auth"
	"smartfactory/internal/knowledge"
)

// Built-in SmartFactory Dual-Graph workflow IDs registered in each company's CortexDB.
const (
	WorkflowFactoryTriage = "factory_triage"
	WorkflowFactoryImpact = "factory_impact"
)

const smartfactoryReworkPolicy = "smartfactory-rework"

// DualGraphOverview summarizes a company's Dual-Graph workflows, projected tool
// capabilities, COLT composite suggestions, and execution cost analytics.
type DualGraphOverview struct {
	Templates    []cortexdb.DualGraphTemplateSummary    `json:"templates"`
	FactoryFlows []string                               `json:"factory_flows"`
	Instances    []cortexdb.WorkflowInstanceSummary     `json:"instances"`
	Capabilities []cortexdb.CapabilityRecord            `json:"capabilities"`
	Composites   []cortexdb.CapabilityCompositeSuggestion `json:"composites,omitempty"`
	CostStats    *cortexdb.ExecutionCostStatsResponse   `json:"cost_stats,omitempty"`
}

func (r *Runner) companyDB(company string) (*cortexdb.DB, error) {
	if r.KB == nil {
		return nil, errors.New("这台服务器没有知识库（没有数据目录）")
	}
	return r.KB.DB(company)
}

// workflowRunner constructs an agent-go v3.89.0 WorkflowRunner backed by the
// company's CortexDB with SmartFactory tools, pricing, IFC taint tracking,
// cluster failover, approval gate, governance role, and SharedFindingBus.
func (r *Runner) workflowRunner(db *cortexdb.DB, company string, who auth.Who) *cortexbridge.WorkflowRunner {
	role := who.RoleIn(company).String()
	if role == "" {
		role = auth.Visitor.String()
	}
	opts := []cortexbridge.WorkflowOption{
		cortexbridge.WithWorkflowWorkerName("smartfactory:" + company),
		cortexbridge.WithWorkflowLogger(r.Log),
		cortexbridge.WithWorkflowPricing(r.Pricing),
		cortexbridge.WithWorkflowAccessRole(role),
		cortexbridge.WithWorkflowRetentionPolicy("90d"),
		cortexbridge.WithWorkflowTaintPolicy(cortexbridge.TaintPolicyRequireApproval),
		cortexbridge.WithWorkflowClusterFailover(true),
		cortexbridge.WithWorkflowSharedBus(cortexbridge.NewSharedFindingBus()),
		cortexbridge.WithWorkflowApproval(func(ctx context.Context, claim cortexdb.WorkflowClaim, tool cortexdb.WorkflowTool, toolArgs map[string]any) error {
			if who.Can(company, auth.Member) {
				if r.Audit != nil {
					r.Audit.Record(who, "workflow", company, tool.Name, claim.InstanceID+"/"+claim.NodeID, "approved", nil)
				}
				return nil
			}
			err := fmt.Errorf("%w: 需要%s以上权限才能执行 %s", cortexbridge.ErrApprovalRequired, auth.Member.Label(), tool.Name)
			if r.Audit != nil {
				r.Audit.Record(who, "workflow", company, tool.Name, claim.InstanceID+"/"+claim.NodeID, "denied", err)
			}
			return err
		}),
	}
	if r.llm != nil {
		opts = append(opts, cortexbridge.WithWorkflowModel(r.llm))
		if r.model != "" {
			opts = append(opts,
				cortexbridge.WithWorkflowNamedModel(r.model, r.llm),
				cortexbridge.WithWorkflowNamedModel("fast", r.llm),
				cortexbridge.WithWorkflowNamedModel("mid", r.llm),
				cortexbridge.WithWorkflowNamedModel("strong", r.llm),
			)
		}
	}

	// Bind SmartFactory live factory & knowledge tools to workflow execution nodes.
	all := tools(r.Store, r.Eng, company)
	if r.KB != nil {
		for _, t := range knowledgeTools(r.KB, company) {
			all[t.name] = t
		}
	}
	if r.Orders != nil {
		t := ordersTool(r.Orders, company)
		all[t.name] = t
	}
	if r.Checks != nil {
		t := checksTool(r.Checks, company)
		all[t.name] = t
	}
	if r.Hints != nil {
		t := anomalyTool(r.Hints, company)
		all[t.name] = t
	}
	if r.Governed != nil {
		t := governedTool(r.Governed, company)
		all[t.name] = t
	}
	if r.Series != nil {
		t := trendTool(r.Series, r.Eng, company)
		all[t.name] = t
	}
	for name, tl := range all {
		tl := tl
		fn := func(ctx context.Context, m map[string]any) (any, error) {
			return tl.run(auth.With(ctx, who), args(m))
		}
		opts = append(opts,
			cortexbridge.WithWorkflowTool("sf."+name, fn),
			cortexbridge.WithWorkflowTool(name, fn),
		)
	}
	return cortexbridge.NewWorkflowRunner(db, opts...)
}

// EnsureDualGraph idempotently registers SmartFactory's projected tool capabilities
// (CortexDB v2.181/v2.182) and built-in industrial Dual-Graph workflows on company's CortexDB.
func (r *Runner) EnsureDualGraph(ctx context.Context, company string) error {
	db, err := r.companyDB(company)
	if err != nil {
		return err
	}
	// Register SmartFactory factory tools with semantic OperatesOn, Inputs/Outputs DataTypes,
	// cluster grouping, and IFC data trust labels.
	wfTools := []cortexdb.WorkflowTool{
		{
			Name:        "sf.twin_machines",
			Kind:        cortexdb.WorkflowToolAPI,
			Description: "读取数字孪生里设备的实时状态、节拍、温度、稼动率与报警。",
			Effect:      cortexdb.WorkflowEffectRead,
			Cluster:     "telemetry",
			DataTrust:   cortexdb.WorkflowDataTrusted,
			OperatesOn:  []string{knowledge.TStation, knowledge.TMachine, knowledge.TLine},
			Inputs:      map[string]string{"query": "FactoryEntityName"},
			Outputs:     map[string]string{"machines": "MachineTelemetryList"},
			InputSchema:  obj(map[string]any{"query": prop("string", "设备编号、设备名或产线名")}),
			OutputSchema: map[string]any{"type": "object"},
		},
		{
			Name:         "sf.machine_anomalies",
			Kind:         cortexdb.WorkflowToolAPI,
			Description:  "查询设备偏离常态基线的异常读数提示（σ 偏离度与平常范围）。",
			Effect:       cortexdb.WorkflowEffectRead,
			Cluster:      "telemetry",
			DataTrust:    cortexdb.WorkflowDataTrusted,
			OperatesOn:   []string{knowledge.TStation, knowledge.TAnomaly},
			Inputs:       map[string]string{"asset": "FactoryEntityName"},
			Outputs:      map[string]string{"hints": "AnomalyHintList"},
			InputSchema:  obj(map[string]any{"asset": prop("string", "工位或设备编号")}),
			OutputSchema: map[string]any{"type": "object"},
		},
		{
			Name:         "sf.search_docs",
			Kind:         cortexdb.WorkflowToolAPI,
			Description:  "检索公司工艺卡、作业指导书、工单与设备近期记录。",
			Effect:       cortexdb.WorkflowEffectRead,
			Cluster:      "knowledge_search",
			DataTrust:    cortexdb.WorkflowDataTrusted,
			OperatesOn:   []string{knowledge.TStation, knowledge.TMachine, knowledge.TLine, knowledge.TProduct, knowledge.TOrder},
			Inputs:       map[string]string{"query": "SearchQuery"},
			Outputs:      map[string]string{"passages": "EvidencePassages"},
			InputSchema:  obj(map[string]any{"query": prop("string", "查询问题"), "limit": prop("integer", "最多返回段数")}, "query"),
			OutputSchema: map[string]any{"type": "object"},
		},
		{
			Name:         "sf.trace_paths",
			Kind:         cortexdb.WorkflowToolAPI,
			Description:  "沿知识图谱按流评分追踪多跳影响链路或按上下文边界展开子图。",
			Effect:       cortexdb.WorkflowEffectRead,
			Cluster:      "graph_traversal",
			DataTrust:    cortexdb.WorkflowDataTrusted,
			OperatesOn:   []string{knowledge.TStation, knowledge.TLine, knowledge.TProduct, knowledge.TCustomer, knowledge.TOrder, knowledge.TSupplier},
			Inputs:       map[string]string{"names": "FactoryEntityName"},
			Outputs:      map[string]string{"paths": "ImpactPaths"},
			InputSchema:  obj(map[string]any{"names": map[string]any{"description": "实体名或实体名列表"}, "max_depth": prop("integer", "最大跳数")}, "names"),
			OutputSchema: map[string]any{"type": "object"},
		},
		{
			Name:         "sf.production_orders",
			Kind:         cortexdb.WorkflowToolAPI,
			Description:  "查询 ERP 生产工单进度、产线、客户与交期。",
			Effect:       cortexdb.WorkflowEffectRead,
			Cluster:      "erp_orders",
			DataTrust:    cortexdb.WorkflowDataTrusted,
			OperatesOn:   []string{knowledge.TOrder, knowledge.TCustomer, knowledge.TProduct, knowledge.TLine},
			Inputs:       map[string]string{"query": "FactoryEntityName"},
			Outputs:      map[string]string{"orders": "ProductionOrderList"},
			InputSchema:  obj(map[string]any{"query": prop("string", "工单号、客户或产品")}),
			OutputSchema: map[string]any{"type": "object"},
		},
		{
			Name:         "sf.recall_experiences",
			Kind:         cortexdb.WorkflowToolAPI,
			Description:  "按相关性、置信度与时效衰减召回本厂沉淀的运维与排障经验。",
			Effect:       cortexdb.WorkflowEffectRead,
			Cluster:      "experience_memory",
			DataTrust:    cortexdb.WorkflowDataTrusted,
			OperatesOn:   []string{cortexdb.ExperienceNodeType, knowledge.TStation},
			Inputs:       map[string]string{"query": "SearchQuery"},
			Outputs:      map[string]string{"experiences": "OperationalExperienceList"},
			InputSchema:  obj(map[string]any{"query": prop("string", "现象或问题")}, "query"),
			OutputSchema: map[string]any{"type": "object"},
		},
		{
			Name:             "sf.save_experience",
			Kind:             cortexdb.WorkflowToolAPI,
			Description:      "将经过确认的排障或工艺调参经验写入公司垂直知识图谱。",
			Effect:           cortexdb.WorkflowEffectWrite,
			Cluster:          "experience_memory",
			DataTrust:        cortexdb.WorkflowDataTrusted,
			RequiresApproval: true,
			OperatesOn:       []string{cortexdb.ExperienceNodeType},
			Inputs:           map[string]string{"lesson": "OperationalLesson"},
			Outputs:          map[string]string{"experience": "SavedExperience"},
			InputSchema: obj(map[string]any{
				"task_type":    prop("string", "分类"),
				"action_taken": prop("string", "措施"),
				"outcome":      prop("string", "结果"),
				"lesson":       prop("string", "经验结论"),
			}, "task_type", "action_taken", "outcome", "lesson"),
			OutputSchema: map[string]any{"type": "object"},
		},
	}
	for _, tl := range wfTools {
		if _, err := db.GetWorkflowTool(ctx, tl.Name); err == nil {
			continue
		}
		if _, err := db.RegisterWorkflowTool(ctx, tl); err != nil {
			return fmt.Errorf("register workflow tool %s: %w", tl.Name, err)
		}
	}

	if _, err := db.GetWorkflowPolicy(ctx, smartfactoryReworkPolicy); err != nil {
		if _, err := db.SaveWorkflowPolicy(ctx, cortexdb.WorkflowPolicy{
			Name:              smartfactoryReworkPolicy,
			Description:       "SmartFactory 并行双图谱执行策略：确定性验证失败时最多自动返工 2 次，耗尽后按部分证据继续汇总。",
			Mode:              cortexdb.WorkflowParallel,
			MaxConcurrency:    4,
			MaxAttempts:       2,
			OnValidationFail:  "rework",
			MaxRework:         2,
			OnReworkExhausted: "continue_partial",
		}); err != nil {
			return fmt.Errorf("save workflow policy: %w", err)
		}
	}

	if _, err := db.GetWorkflowDefinition(ctx, WorkflowFactoryTriage); err != nil {
		if _, err := db.SaveWorkflowDefinition(ctx, factoryTriageDefinition()); err != nil {
			return fmt.Errorf("save %s workflow: %w", WorkflowFactoryTriage, err)
		}
	}
	if _, err := db.GetWorkflowDefinition(ctx, WorkflowFactoryImpact); err != nil {
		if _, err := db.SaveWorkflowDefinition(ctx, factoryImpactDefinition()); err != nil {
			return fmt.Errorf("save %s workflow: %w", WorkflowFactoryImpact, err)
		}
	}
	return nil
}

func factoryTriageDefinition() cortexdb.WorkflowDefinition {
	return cortexdb.WorkflowDefinition{
		ID:          WorkflowFactoryTriage,
		Description: "SmartFactory 设备异常双图谱研判：并行采集数字孪生实时态与流评分影响路径，读取历史经验后综合诊断，并由垂直图谱做零 LLM 确定性事实核验。",
		Policy:      smartfactoryReworkPolicy,
		InputSchema: obj(map[string]any{
			"asset":   prop("string", "异常设备或工位编号，如 IH-101"),
			"symptom": prop("string", "异常现象描述"),
		}, "asset", "symptom"),
		Nodes: []cortexdb.WorkflowNode{
			{
				ID:           "telemetry",
				Kind:         "execution",
				Name:         "采集孪生设备实时状态",
				Tools:        []string{"sf.twin_machines"},
				Bind:         map[string]string{"query": "input.asset"},
				InputSchema:  obj(map[string]any{"query": prop("string", "设备编号")}),
				OutputSchema: map[string]any{"type": "object"},
			},
			{
				ID:           "impact_paths",
				Kind:         "execution",
				Name:         "追踪流评分上下游影响路径",
				Tools:        []string{"sf.trace_paths"},
				Bind:         map[string]string{"names": "input.asset"},
				Const:        map[string]any{"max_depth": 4},
				InputSchema:  obj(map[string]any{"names": prop("string", "设备编号"), "max_depth": prop("integer", "最大跳数")}),
				OutputSchema: map[string]any{"type": "object"},
			},
			{
				ID:    "diagnose",
				Kind:  cortexdb.WorkflowReasoning,
				Name:  "结合孪生、工艺路径与历史经验进行根因研判",
				After: []string{"telemetry", "impact_paths"},
				Bind: map[string]string{
					"asset":     "input.asset",
					"symptom":   "input.symptom",
					"telemetry": "telemetry.output",
					"paths":     "impact_paths.output",
				},
				Memory: cortexdb.WorkflowMemory{
					Reads: []cortexdb.WorkflowMemoryOp{
						{Op: "experiences", As: "past_experiences", Args: map[string]any{"query": "{{input.asset}} {{input.symptom}}", "top_k": 5}},
						{Op: "paths", As: "flow_paths", Args: map[string]any{"entity_names": []string{"{{input.asset}}"}, "scoring_mode": "flow", "max_depth": 3}},
					},
				},
				OutputSchema: map[string]any{
					"type":     "object",
					"required": []string{"root_cause", "affected_scope", "recommended_actions", "claims"},
					"properties": map[string]any{
						"root_cause":          map[string]any{"type": "string"},
						"affected_scope":      map[string]any{"type": "string"},
						"recommended_actions": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"claims": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type":     "object",
								"required": []string{"subject", "relation", "object"},
								"properties": map[string]any{
									"subject":  map[string]any{"type": "string"},
									"relation": map[string]any{"type": "string"},
									"object":   map[string]any{"type": "string"},
								},
							},
						},
					},
				},
			},
			{
				ID:           "verify",
				Kind:         "validation",
				Name:         "垂直知识图谱确定性事实核验",
				After:        []string{"diagnose"},
				Validates:    []string{"diagnose"},
				RedoFrom:     "diagnose",
				AutoValidate: true,
				Bind:         map[string]string{"claims": "diagnose.output.claims"},
				Checks: []cortexdb.WorkflowGraphCheck{
					{
						Kind:        cortexdb.WorkflowCheckVerifyClaims,
						AllowAbsent: true,
						Args:        map[string]any{"claims": "{{input.claims}}"},
					},
				},
			},
		},
	}
}

func factoryImpactDefinition() cortexdb.WorkflowDefinition {
	return cortexdb.WorkflowDefinition{
		ID:          WorkflowFactoryImpact,
		Description: "SmartFactory 工艺/设备变更影响评估：流评分路径检索影响链 + 文档检索 + 综合评估 + 确定性图谱核验。",
		Policy:      smartfactoryReworkPolicy,
		InputSchema: obj(map[string]any{
			"target": prop("string", "拟变更的设备、产线、物料或产品"),
			"change": prop("string", "变更内容"),
		}, "target", "change"),
		Nodes: []cortexdb.WorkflowNode{
			{
				ID:           "graph_impact",
				Kind:         "execution",
				Name:         "追踪变更对象的流评分影响链",
				Tools:        []string{"sf.trace_paths"},
				Bind:         map[string]string{"names": "input.target"},
				Const:        map[string]any{"max_depth": 4},
				InputSchema:  obj(map[string]any{"names": prop("string", "变更对象"), "max_depth": prop("integer", "最大跳数")}),
				OutputSchema: map[string]any{"type": "object"},
			},
			{
				ID:           "docs",
				Kind:         "execution",
				Name:         "检索相关工艺与质量文档",
				Tools:        []string{"sf.search_docs"},
				Bind:         map[string]string{"query": "input.target"},
				Const:        map[string]any{"limit": 6},
				InputSchema:  obj(map[string]any{"query": prop("string", "查询词"), "limit": prop("integer", "条数")}),
				OutputSchema: map[string]any{"type": "object"},
			},
			{
				ID:    "assess",
				Kind:  cortexdb.WorkflowReasoning,
				Name:  "评估变更影响面与风险控制措施",
				After: []string{"graph_impact", "docs"},
				Bind: map[string]string{
					"target": "input.target",
					"change": "input.change",
					"impact": "graph_impact.output",
					"docs":   "docs.output",
				},
				OutputSchema: map[string]any{
					"type":     "object",
					"required": []string{"risk_level", "impacted_entities", "mitigations", "claims"},
					"properties": map[string]any{
						"risk_level":        map[string]any{"type": "string"},
						"impacted_entities": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"mitigations":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"claims": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type":     "object",
								"required": []string{"subject", "relation", "object"},
								"properties": map[string]any{
									"subject":  map[string]any{"type": "string"},
									"relation": map[string]any{"type": "string"},
									"object":   map[string]any{"type": "string"},
								},
							},
						},
					},
				},
			},
			{
				ID:           "verify",
				Kind:         "validation",
				Name:         "垂直知识图谱确定性核验",
				After:        []string{"assess"},
				Validates:    []string{"assess"},
				RedoFrom:     "assess",
				AutoValidate: true,
				Bind:         map[string]string{"claims": "assess.output.claims"},
				Checks: []cortexdb.WorkflowGraphCheck{
					{
						Kind:        cortexdb.WorkflowCheckVerifyClaims,
						AllowAbsent: true,
						Args:        map[string]any{"claims": "{{input.claims}}"},
					},
				},
			},
		},
	}
}

// InstallWorkflowTemplate installs either SmartFactory's built-in industrial Dual-Graph
// workflows (when template is empty / "factory" / "factory_triage" / "factory_impact") or
// one of CortexDB v2.181+'s built-in Dual-Graph starter templates ("incident_triage",
// "change_impact", "verified_research").
func (r *Runner) InstallWorkflowTemplate(ctx context.Context, company, template string) (*cortexdb.DualGraphTemplateInstallResponse, error) {
	if err := r.EnsureDualGraph(ctx, company); err != nil {
		return nil, err
	}
	template = strings.TrimSpace(template)
	if template == "" || template == "factory" || template == WorkflowFactoryTriage || template == WorkflowFactoryImpact {
		return &cortexdb.DualGraphTemplateInstallResponse{
			Template:        cmpOr(template, "factory"),
			WorkflowID:      WorkflowFactoryTriage,
			WorkflowVersion: 1,
			PolicyName:      smartfactoryReworkPolicy,
			PolicyVersion:   1,
			Tools: []string{
				"sf.twin_machines", "sf.machine_anomalies", "sf.search_docs", "sf.trace_paths",
				"sf.production_orders", "sf.recall_experiences", "sf.save_experience",
			},
		}, nil
	}
	db, err := r.companyDB(company)
	if err != nil {
		return nil, err
	}
	wfRunner := r.workflowRunner(db, company, auth.Who{})
	return wfRunner.InstallTemplate(ctx, cortexdb.DualGraphTemplateInstallRequest{Template: template})
}

// RunWorkflow starts and executes a Dual-Graph workflow on company's CortexDB using
// agent-go v3.89.0's WorkflowRunner.
func (r *Runner) RunWorkflow(ctx context.Context, company, workflow string, input map[string]any, who auth.Who) (cortexdb.WorkflowInstance, error) {
	if r.llm == nil {
		return cortexdb.WorkflowInstance{}, ErrNoModel
	}
	if err := r.EnsureDualGraph(ctx, company); err != nil {
		return cortexdb.WorkflowInstance{}, err
	}
	db, err := r.companyDB(company)
	if err != nil {
		return cortexdb.WorkflowInstance{}, err
	}
	workflow = strings.TrimSpace(workflow)
	if workflow == "" {
		workflow = WorkflowFactoryTriage
	}
	wfRunner := r.workflowRunner(db, company, who)
	// If the requested name is a CortexDB starter template and not yet installed, install it idempotently.
	if _, err := db.GetWorkflowDefinition(ctx, workflow); err != nil {
		for _, tpl := range cortexdb.ListDualGraphTemplates() {
			if tpl.Name == workflow {
				if _, ierr := wfRunner.InstallTemplate(ctx, cortexdb.DualGraphTemplateInstallRequest{Template: workflow}); ierr != nil {
					return cortexdb.WorkflowInstance{}, ierr
				}
				break
			}
		}
	}
	inst, err := wfRunner.Start(ctx, cortexdb.WorkflowStartRequest{
		Workflow: workflow,
		Input:    input,
	})
	if err != nil {
		return cortexdb.WorkflowInstance{}, err
	}
	return wfRunner.Run(ctx, inst.ID)
}

// ForkWorkflow replays a workflow instance from a specific node checkpoint (CortexDB v2.183.0).
func (r *Runner) ForkWorkflow(ctx context.Context, company string, req cortexdb.WorkflowForkRequest, who auth.Who) (cortexdb.WorkflowInstance, error) {
	db, err := r.companyDB(company)
	if err != nil {
		return cortexdb.WorkflowInstance{}, err
	}
	return r.workflowRunner(db, company, who).ForkFromNode(ctx, req)
}

// WorkflowOverview returns available Dual-Graph templates, recent workflow instances,
// projected capabilities, composite suggestions, and execution cost stats for company.
func (r *Runner) WorkflowOverview(ctx context.Context, company string) (*DualGraphOverview, error) {
	db, err := r.companyDB(company)
	if err != nil {
		return nil, err
	}
	out := &DualGraphOverview{
		Templates:    cortexdb.ListDualGraphTemplates(),
		FactoryFlows: []string{WorkflowFactoryTriage, WorkflowFactoryImpact},
		Instances:    []cortexdb.WorkflowInstanceSummary{},
		Capabilities: []cortexdb.CapabilityRecord{},
	}
	if insts, err := db.ListWorkflowInstances(ctx, cortexdb.WorkflowInstancesRequest{Limit: 30}); err == nil {
		out.Instances = insts.Instances
	}
	if caps, err := db.DiscoverCapabilities(ctx, cortexdb.CapabilityDiscoverRequest{IncludeCollaborators: true}); err == nil {
		out.Capabilities = caps.Capabilities
	}
	if comp, err := db.SuggestCompositeCapabilities(ctx, cortexdb.CapabilitySuggestCompositesRequest{Limit: 10}); err == nil {
		out.Composites = comp.Suggestions
	}
	if stats, err := db.ExecutionCostStats(ctx, cortexdb.ExecutionCostStatsRequest{Limit: 200}); err == nil {
		out.CostStats = stats
	}
	return out, nil
}

// GetWorkflowInstance returns one workflow instance's full state and node outputs.
func (r *Runner) GetWorkflowInstance(ctx context.Context, company, id string) (cortexdb.WorkflowInstance, error) {
	db, err := r.companyDB(company)
	if err != nil {
		return cortexdb.WorkflowInstance{}, err
	}
	return db.GetWorkflowInstance(ctx, id)
}

// PlanToolChain computes a trust-preferred multi-step tool chain across projected
// capabilities using CortexDB v2.182.0 NESTFUL planning.
func (r *Runner) PlanToolChain(ctx context.Context, company string, req cortexdb.CapabilityPlanChainRequest) (*cortexdb.CapabilityPlanChainResponse, error) {
	if err := r.EnsureDualGraph(ctx, company); err != nil {
		return nil, err
	}
	db, err := r.companyDB(company)
	if err != nil {
		return nil, err
	}
	return r.workflowRunner(db, company, auth.Who{}).PlanChain(ctx, req)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
