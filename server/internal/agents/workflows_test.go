package agents

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/liliang-cn/agent-go/v3/pkg/domain"
	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"

	"smartfactory/internal/audit"
	"smartfactory/internal/auth"
	"smartfactory/internal/engine"
	"smartfactory/internal/knowledge"
)

type harnessMockLLM struct{}

func (m *harnessMockLLM) Generate(context.Context, string, *domain.GenerationOptions) (string, error) {
	return "ok", nil
}
func (m *harnessMockLLM) Stream(context.Context, string, *domain.GenerationOptions, func(string)) error {
	return nil
}
func (m *harnessMockLLM) GenerateWithTools(context.Context, []domain.Message, []domain.ToolDefinition, *domain.GenerationOptions) (*domain.GenerationResult, error) {
	return &domain.GenerationResult{
		Content:      "IH-101 当前处于运行状态，下游为锻压工位。",
		FinishReason: "stop",
		Usage: &domain.TokenUsage{
			PromptTokens:       1200,
			CompletionTokens:   300,
			CachedPromptTokens: 400,
		},
	}, nil
}
func (m *harnessMockLLM) StreamWithTools(_ context.Context, msgs []domain.Message, defs []domain.ToolDefinition, opts *domain.GenerationOptions, cb domain.ToolCallCallback) error {
	res, err := m.GenerateWithTools(context.Background(), msgs, defs, opts)
	if err != nil {
		return err
	}
	return cb(res)
}
func (m *harnessMockLLM) GenerateStructured(_ context.Context, _ string, _ any, _ *domain.GenerationOptions) (*domain.StructuredResult, error) {
	payload := map[string]any{
		"root_cause":          "IH-101 加热温度偏高，疑似冷却水回路流量不足",
		"affected_scope":      "曲轴 1 线及下游锻压工位",
		"recommended_actions": []string{"检查冷却水过滤器压差", "复核感应电源功率设定"},
		"claims": []map[string]any{
			{"subject": "IH-101", "relation": knowledge.RIsA, "object": "中频感应加热炉"},
		},
	}
	raw, _ := json.Marshal(payload)
	return &domain.StructuredResult{
		Data:  payload,
		Raw:   string(raw),
		Valid: true,
		Usage: &domain.TokenUsage{
			PromptTokens:     800,
			CompletionTokens: 200,
		},
	}, nil
}
func (m *harnessMockLLM) RecognizeIntent(context.Context, string) (*domain.IntentResult, error) {
	return nil, nil
}

func TestAgentGoHarnessExecutionObserverCostAndDualGraphWorkflow(t *testing.T) {
	if _, err := os.Stat("../engine/js/engine.js"); err != nil {
		t.Skip("engine bundle not built (npm run build:engine)")
	}
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("AGENTGO_HOME", t.TempDir())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	eng, err := engine.New(log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go eng.Run(ctx)

	kb, err := knowledge.Open(t.TempDir(), eng, log)
	if err != nil {
		t.Fatal(err)
	}
	defer kb.Close()
	if err := kb.SyncProcess(ctx, "huaduan"); err != nil {
		t.Fatal(err)
	}

	trail, err := audit.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	defer trail.Close()

	r, err := New(t.TempDir(), eng, log)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.KB = kb
	r.Audit = trail
	r.llm = &harnessMockLLM{}
	r.model = "deepseek-chat"

	if err := r.Ensure("huaduan"); err != nil {
		t.Fatal(err)
	}
	list, err := r.Store.Agents("huaduan")
	if err != nil || len(list) == 0 {
		t.Fatalf("agents: %v %d", err, len(list))
	}
	a := list[0]
	conv, err := r.Store.CreateConversation("huaduan", a.ID, "李工", "排障测试")
	if err != nil {
		t.Fatal(err)
	}
	member := auth.Who{Name: "李工", Role: auth.Member, Companies: []string{"huaduan"}}

	// 1. Ask records ExecutionObserver trace into company's CortexDB and reports Usage + CostUSD.
	var complete Event
	if err := r.Ask(ctx, a, conv.ID, "IH-101 情况如何？", member, func(ev Event) {
		if ev.Kind == "complete" {
			complete = ev
		}
	}); err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if complete.Kind != "complete" || !strings.Contains(complete.Text, "IH-101") {
		t.Fatalf("unexpected complete event: %+v", complete)
	}
	if complete.Usage == nil || complete.Usage.PromptTokens+complete.Usage.CompletionTokens == 0 || complete.CostUSD <= 0 {
		t.Fatalf("expected non-zero Usage and CostUSD from PricingTable, got usage=%+v cost=%v", complete.Usage, complete.CostUSD)
	}
	stats, err := kb.ExecutionCostStats(ctx, "huaduan", cortexdb.ExecutionCostStatsRequest{Limit: 50})
	if err != nil {
		t.Fatalf("ExecutionCostStats: %v", err)
	}
	if stats.RunsInspected == 0 || stats.TotalCalls == 0 {
		t.Fatalf("expected ExecutionObserver to write runs/steps into CortexDB, got %+v", stats)
	}

	// 2. Dual-Graph capability projection + factory_triage workflow end-to-end execution + fork.
	inst, err := r.RunWorkflow(ctx, "huaduan", WorkflowFactoryTriage, map[string]any{
		"asset":   "IH-101",
		"symptom": "加热炉温度持续偏高",
	}, member)
	if err != nil {
		t.Fatalf("RunWorkflow(factory_triage): %v", err)
	}
	if inst.Status != cortexdb.WorkflowInstanceCompleted {
		t.Fatalf("workflow status = %s, want done (nodes=%+v)", inst.Status, inst.Nodes)
	}
	ov, err := r.WorkflowOverview(ctx, "huaduan")
	if err != nil {
		t.Fatalf("WorkflowOverview: %v", err)
	}
	if len(ov.Capabilities) < 5 {
		t.Fatalf("expected projected SmartFactory capabilities in vertical graph, got %d", len(ov.Capabilities))
	}
	if len(ov.Instances) == 0 {
		t.Fatalf("expected recorded workflow instances")
	}

	// 3. Checkpoint replay via ForkWorkflow (CortexDB v2.183.0)
	forked, err := r.ForkWorkflow(ctx, "huaduan", cortexdb.WorkflowForkRequest{
		SourceInstanceID: inst.ID,
		FromNodeID:       "diagnose",
		Reason:           "复核工艺参数后重新诊断",
	}, member)
	if err != nil {
		t.Fatalf("ForkWorkflow: %v", err)
	}
	if forked.ID == "" || forked.ID == inst.ID {
		t.Fatalf("unexpected forked workflow id: %q", forked.ID)
	}

	// 4. Install a CortexDB built-in Dual-Graph starter template (incident_triage)
	tplRes, err := r.InstallWorkflowTemplate(ctx, "huaduan", "incident_triage")
	if err != nil {
		t.Fatalf("InstallWorkflowTemplate(incident_triage): %v", err)
	}
	if tplRes.WorkflowID == "" {
		t.Fatalf("expected WorkflowID from InstallWorkflowTemplate, got %+v", tplRes)
	}
}
