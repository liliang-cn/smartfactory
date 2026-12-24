package ops

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"

	"smartfactory/internal/agents"
	"smartfactory/internal/audit"
	"smartfactory/internal/auth"
	"smartfactory/internal/engine"
	"smartfactory/internal/knowledge"
	"smartfactory/internal/objects"
	"smartfactory/internal/pipelines"
)

var newConsoleReadTools = []string{
	"object_types",
	"object_records",
	"knowledge_health",
	"knowledge_paths",
	"experience_recall",
	"workflows_overview",
	"pipelines_overview",
}

func TestConsolePromptIncludesNewTools(t *testing.T) {
	for _, name := range newConsoleReadTools {
		if !strings.Contains(consolePrompt, name) {
			t.Errorf("consolePrompt missing tool %q", name)
		}
	}
}

func TestConsoleToolsRegistration(t *testing.T) {
	o := &Ops{}
	tools := o.consoleTools(context.Background(), admin, func(agents.Event) {})

	byName := make(map[string]consoleTool, len(tools))
	for _, tool := range tools {
		if tool.name == "" {
			t.Fatal("console tool with empty name")
		}
		if _, dup := byName[tool.name]; dup {
			t.Fatalf("duplicate console tool %q", tool.name)
		}
		if strings.TrimSpace(tool.desc) == "" {
			t.Errorf("console tool %q has empty description", tool.name)
		}
		if tool.params["type"] != "object" {
			t.Errorf("console tool %q params type = %v, want object", tool.name, tool.params["type"])
		}
		byName[tool.name] = tool
	}

	wantReq := map[string][]string{
		"object_types":       {"company"},
		"object_records":     {"company", "type"},
		"knowledge_health":   {"company"},
		"knowledge_paths":    {"company", "names"},
		"experience_recall":  {"company", "query"},
		"workflows_overview": {"company"},
		"pipelines_overview": {"company"},
	}
	for _, name := range newConsoleReadTools {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("consoleTools missing %q", name)
		}
		req, _ := tool.params["required"].([]string)
		for _, field := range wantReq[name] {
			if !slices.Contains(req, field) {
				t.Errorf("tool %q required fields %v missing %q", name, req, field)
			}
		}
	}
}

func TestConsoleReadOnlyToolsExecutionAndScope(t *testing.T) {
	if _, err := os.Stat("../engine/js/engine.js"); err != nil {
		t.Skip("engine bundle not built (npm run build:engine)")
	}
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("AGENTGO_HOME", t.TempDir())

	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	eng, err := engine.NewOffline(log)
	if err != nil {
		t.Fatal(err)
	}
	eng.Dir = t.TempDir()
	if r := eng.CreateCompany([]byte(scopeCompany)); !r.OK {
		t.Fatal(r.Errors)
	}

	trail, err := audit.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { trail.Close() })

	objSvc, err := objects.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { objSvc.Close() })

	kb, err := knowledge.Open(t.TempDir(), eng, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(kb.Close)
	if err := kb.SyncProcess(ctx, "testco"); err != nil {
		t.Fatal(err)
	}

	ag, err := agents.New(t.TempDir(), eng, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.Close() })
	ag.KB = kb

	pipeSvc, err := pipelines.Open(t.TempDir(), kb, nil, log)
	if err != nil {
		t.Fatal(err)
	}

	o := &Ops{
		Engine:    eng,
		Audit:     trail,
		Objects:   objSvc,
		KB:        kb,
		Agents:    ag,
		Pipelines: pipeSvc,
	}

	// Seed a custom object type + record and an operational experience.
	if _, err := o.SaveObjectType(admin, "test", "testco", objects.Type{
		ID:   "molds",
		Name: "模具台账",
		Fields: []objects.Field{
			{Key: "name", Label: "名称", Kind: "text", Required: true},
			{Key: "status", Label: "状态", Kind: "text"},
		},
		Title: "name",
	}); err != nil {
		t.Fatal(err)
	}
	rec, err := o.CreateObject(admin, "test", "testco", "molds", objects.Record{
		ID:   "M-01",
		Data: map[string]any{"name": "曲轴终锻模", "status": "active"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.KnowledgeSaveExperience(ctx, admin, "test", "testco", cortexdb.AgentExperience{
		TaskType:       "anomaly_triage",
		ActionTaken:    "清洗感应炉冷却水过滤器",
		ContextSummary: "IH-101 温度持续偏高",
		Outcome:        "success",
		Lesson:         "感应炉温升漂移优先排查冷却水回路压差与滤网堵塞",
		Confidence:     0.9,
	}); err != nil {
		t.Fatal(err)
	}

	runTool := func(who auth.Who, name string, args map[string]any) (any, error) {
		t.Helper()
		for _, tool := range o.consoleTools(ctx, who, func(agents.Event) {}) {
			if tool.name == name {
				return tool.run(args)
			}
		}
		t.Fatalf("tool %q not found", name)
		return nil, nil
	}

	// 1. object_types (list + single)
	v, err := runTool(admin, "object_types", map[string]any{"company": "testco"})
	if err != nil {
		t.Fatalf("object_types: %v", err)
	}
	types, ok := v.([]objects.Type)
	if !ok || len(types) != 1 || types[0].ID != "molds" {
		t.Fatalf("object_types got %#v", v)
	}
	v, err = runTool(admin, "object_types", map[string]any{"company": "testco", "type": "molds"})
	if err != nil {
		t.Fatalf("object_types(type): %v", err)
	}
	if typ, ok := v.(*objects.Type); !ok || typ.ID != "molds" {
		t.Fatalf("object_types(type) got %#v", v)
	}

	// 2. object_records (filter + single)
	v, err = runTool(admin, "object_records", map[string]any{
		"company": "testco",
		"type":    "molds",
		"q":       "曲轴",
		"field":   "status",
		"value":   "active",
		"limit":   float64(10),
	})
	if err != nil {
		t.Fatalf("object_records: %v", err)
	}
	page, ok := v.(*objects.Page)
	if !ok || len(page.Records) != 1 || page.Records[0].ID != rec.ID {
		t.Fatalf("object_records got %#v", v)
	}
	v, err = runTool(admin, "object_records", map[string]any{"company": "testco", "type": "molds", "id": rec.ID})
	if err != nil {
		t.Fatalf("object_records(id): %v", err)
	}
	if got, ok := v.(*objects.Record); !ok || got.ID != rec.ID {
		t.Fatalf("object_records(id) got %#v", v)
	}

	// 3. knowledge_health
	v, err = runTool(admin, "knowledge_health", map[string]any{"company": "testco"})
	if err != nil {
		t.Fatalf("knowledge_health: %v", err)
	}
	if _, ok := v.(*cortexdb.GraphHealthReport); !ok {
		t.Fatalf("knowledge_health got %T", v)
	}

	// 4. knowledge_paths (validation + call)
	if _, err := runTool(admin, "knowledge_paths", map[string]any{"company": "testco", "names": []any{}}); err == nil {
		t.Fatal("knowledge_paths with empty names should fail")
	}
	v, err = runTool(admin, "knowledge_paths", map[string]any{
		"company":   "testco",
		"names":     []any{"曲轴线", "连杆线"},
		"max_depth": float64(3),
		"max_paths": float64(5),
	})
	if err != nil {
		t.Fatalf("knowledge_paths: %v", err)
	}
	if _, ok := v.(*cortexdb.ToolSearchPathsResponse); !ok {
		t.Fatalf("knowledge_paths got %T", v)
	}

	// 5. experience_recall
	v, err = runTool(admin, "experience_recall", map[string]any{
		"company":   "testco",
		"query":     "感应炉 温度 冷却水",
		"task_type": "anomaly_triage",
		"limit":     float64(5),
	})
	if err != nil {
		t.Fatalf("experience_recall: %v", err)
	}
	expRes, ok := v.(*cortexdb.ExperienceRecallResponse)
	if !ok || len(expRes.Experiences) == 0 {
		t.Fatalf("experience_recall got %#v", v)
	}

	// 6. workflows_overview
	v, err = runTool(admin, "workflows_overview", map[string]any{"company": "testco"})
	if err != nil {
		t.Fatalf("workflows_overview: %v", err)
	}
	if _, ok := v.(*agents.DualGraphOverview); !ok {
		t.Fatalf("workflows_overview got %T", v)
	}

	// 7. pipelines_overview
	v, err = runTool(admin, "pipelines_overview", map[string]any{"company": "testco"})
	if err != nil {
		t.Fatalf("pipelines_overview: %v", err)
	}
	if _, ok := v.(*pipelines.Overview); !ok {
		t.Fatalf("pipelines_overview got %T", v)
	}

	// Scope check: another company's admin is refused across all 7 tools.
	otherAdmin := auth.Who{Name: "别家管理员", Role: auth.Admin, Key: "k-other", Companies: []string{"other"}}
	cases := []struct {
		name string
		args map[string]any
	}{
		{"object_types", map[string]any{"company": "testco"}},
		{"object_records", map[string]any{"company": "testco", "type": "molds"}},
		{"knowledge_health", map[string]any{"company": "testco"}},
		{"knowledge_paths", map[string]any{"company": "testco", "names": []any{"曲轴线"}}},
		{"experience_recall", map[string]any{"company": "testco", "query": "感应炉"}},
		{"workflows_overview", map[string]any{"company": "testco"}},
		{"pipelines_overview", map[string]any{"company": "testco"}},
	}
	for _, tc := range cases {
		_, err := runTool(otherAdmin, tc.name, tc.args)
		var oe *Error
		if !errors.As(err, &oe) || oe.Code != 403 {
			t.Errorf("tool %q with out-of-scope admin: got err=%v, want 403 *ops.Error", tc.name, err)
		}
	}
}
