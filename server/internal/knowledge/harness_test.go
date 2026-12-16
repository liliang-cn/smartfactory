package knowledge

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"

	"smartfactory/internal/engine"
)

func TestCortexDBHarnessFeatures(t *testing.T) {
	if _, err := os.Stat("../engine/js/engine.js"); err != nil {
		t.Skip("engine bundle not built (npm run build:engine)")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go eng.Run(ctx)
	kb, err := Open(t.TempDir(), eng, log)
	if err != nil {
		t.Fatal(err)
	}
	defer kb.Close()

	if err := kb.SyncProcess(ctx, "huaduan"); err != nil {
		t.Fatal(err)
	}

	// 1. Flow-scored path retrieval (CortexDB v2.183.0)
	paths, err := kb.SearchPaths(ctx, "huaduan", []string{"ih101", "中频感应加热炉"}, PathOptions{
		MaxDepth:    4,
		ScoringMode: "flow",
		MaxPaths:    6,
		WithText:    true,
	})
	if err != nil {
		t.Fatalf("SearchPaths: %v", err)
	}
	if len(paths.Paths) == 0 {
		t.Fatalf("expected flow-scored paths between IH-101 and 中频感应加热炉, got 0 (seeds=%+v unresolved=%v)", paths.Seeds, paths.Unresolved)
	}

	// 2. Contextual GraphBoundary expansion (CortexDB v2.181.0)
	exp, err := kb.Expand(ctx, "huaduan", []string{"IH-101"}, 2, 30, &cortexdb.GraphBoundary{
		StopNodeTypes:    []string{TPlant, TCompany},
		ExcludeNodeTypes: []string{TCheck},
	})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if len(exp.Nodes) < 2 {
		t.Fatalf("expected expanded neighborhood around IH-101, got %d nodes", len(exp.Nodes))
	}
	for _, e := range exp.Edges {
		if e.EdgeType == "co_occurs" {
			t.Fatalf("Expand returned excluded co_occurs edge: %+v", e)
		}
	}

	// 3. Extended GraphHealth (CortexDB v2.183.0)
	health, err := kb.Health(ctx, "huaduan")
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if health.Freshness == nil {
		t.Fatalf("expected Freshness in GraphHealthReport")
	}

	// 4. Structured operational Experience memory (CortexDB v2.183.0)
	saved, err := kb.SaveExperience(ctx, "huaduan", cortexdb.AgentExperience{
		TaskType:       "anomaly_triage",
		ActionTaken:    "检查 IH-101 感应线圈冷却水流量并清理过滤器",
		ContextSummary: "IH-101 加热温度偏高 3.5σ",
		Outcome:        "success",
		Lesson:         "IH-101 温度突升先排查冷却水过滤器压差，清理后 15 分钟恢复",
		Confidence:     0.9,
		Provenance:     "curated",
	})
	if err != nil || saved.ID == "" {
		t.Fatalf("SaveExperience: %+v %v", saved, err)
	}
	recalled, err := kb.RecallExperiences(ctx, "huaduan", cortexdb.ExperienceRecallRequest{
		Query:    "IH-101 冷却水 温度偏高",
		TaskType: "anomaly_triage",
		TopK:     5,
	})
	if err != nil {
		t.Fatalf("RecallExperiences: %v", err)
	}
	if len(recalled.Experiences) == 0 || !strings.Contains(recalled.Experiences[0].Lesson, "过滤器") {
		t.Fatalf("expected recalled experience about 过滤器, got %+v", recalled.Experiences)
	}

	// 5. Conflict scan, cost stats & governance audit (CortexDB v2.180/v2.183)
	if _, err := kb.ScanConflicts(ctx, "huaduan", cortexdb.MemoryConflictsScanRequest{DryRun: true}); err != nil {
		t.Fatalf("ScanConflicts: %v", err)
	}
	if _, err := kb.ExecutionCostStats(ctx, "huaduan", cortexdb.ExecutionCostStatsRequest{Limit: 20}); err != nil {
		t.Fatalf("ExecutionCostStats: %v", err)
	}
	if _, err := kb.ExecutionAudit(ctx, "huaduan", cortexdb.ExecutionAuditRequest{Limit: 20}); err != nil {
		t.Fatalf("ExecutionAudit: %v", err)
	}

	// 6. LiveView /workflows Dual-Graph endpoint (CortexDB v2.181.0)
	sv, err := kb.View("huaduan")
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/workflows", nil)
	sv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("LiveView /api/workflows status=%d body=%s", rec.Code, rec.Body.String())
	}
}
