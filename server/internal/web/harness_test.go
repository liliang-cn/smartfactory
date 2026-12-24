package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"smartfactory/internal/agents"
	"smartfactory/internal/audit"
	"smartfactory/internal/auth"
	"smartfactory/internal/config"
	"smartfactory/internal/engine"
	"smartfactory/internal/knowledge"
	"smartfactory/internal/pipelines"
	"smartfactory/internal/series"
	"smartfactory/internal/tags"
)

func TestKnowledgeHarnessAndWorkflowRoutes(t *testing.T) {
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
	eng.Dir = t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); <-eng.Done })
	go eng.Run(ctx)

	kb, err := knowledge.Open(t.TempDir(), eng, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(kb.Close)
	if err := kb.SyncProcess(ctx, "huaduan"); err != nil {
		t.Fatal(err)
	}
	ag, err := agents.New(t.TempDir(), eng, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ag.Close() })
	ag.KB = kb

	trail, _ := audit.Open(t.TempDir(), log)
	t.Cleanup(func() { trail.Close() })

	admin, ak := auth.NewToken("厂长", auth.Admin, []string{"huaduan"}, "")
	member, mk := auth.NewToken("计划员", auth.Member, []string{"huaduan"}, "")
	srv := &Server{Hub: tags.NewHub(), Engine: eng, Keys: keyring(t, "", ak, mk), Audit: trail, Log: log, Knowledge: kb, Agents: ag}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	call := func(token, method, path string, body any) (int, []byte) {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, r)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b
	}

	// 1. GraphHealth
	if code, b := call(member, "GET", "/api/knowledge/huaduan/health", nil); code != 200 {
		t.Fatalf("health: %d %s", code, b)
	}
	// 2. Flow-scored paths
	if code, b := call(member, "GET", "/api/knowledge/huaduan/paths?names=IH-101,中频感应加热炉&scoring_mode=flow", nil); code != 200 {
		t.Fatalf("paths: %d %s", code, b)
	}
	// 3. GraphBoundary expand
	if code, b := call(member, "POST", "/api/knowledge/huaduan/expand", map[string]any{
		"names":    []string{"IH-101"},
		"max_hops": 2,
		"boundary": map[string]any{"stop_node_types": []string{"plant"}},
	}); code != 200 {
		t.Fatalf("expand: %d %s", code, b)
	}
	// 4. Experience save & recall
	if code, b := call(member, "POST", "/api/knowledge/huaduan/experiences", map[string]any{
		"task_type":    "anomaly_triage",
		"action_taken": "清理冷却水过滤器",
		"outcome":      "success",
		"lesson":       "IH-101 温度波动优先检查冷却水压差",
	}); code != 200 {
		t.Fatalf("save experience: %d %s", code, b)
	}
	if code, b := call(member, "GET", "/api/knowledge/huaduan/experiences?q=IH-101", nil); code != 200 {
		t.Fatalf("recall experiences: %d %s", code, b)
	}
	// Experience save omitting task_type defaults cleanly instead of 500
	if code, b := call(member, "POST", "/api/knowledge/huaduan/experiences", map[string]any{
		"lesson": "换模后首件尺寸需复核",
	}); code != 200 {
		t.Fatalf("save minimal experience: %d %s", code, b)
	}
	// 5. Alchemy v0.8.0 ontology extraction JSON schema
	if code, b := call(member, "GET", "/api/knowledge/huaduan/ontology/extraction-schema?strict=1", nil); code != 200 {
		t.Fatalf("extraction-schema: %d %s", code, b)
	}
	// 6. Admin-only workflow install & execution stats/audit
	if code, _ := call(member, "POST", "/api/knowledge/huaduan/workflows/install", map[string]any{"template": "factory"}); code != 403 {
		t.Fatalf("member should not install workflow template: %d", code)
	}
	if code, b := call(admin, "POST", "/api/knowledge/huaduan/workflows/install", map[string]any{"template": "factory"}); code != 200 {
		t.Fatalf("admin install workflow: %d %s", code, b)
	}
	if code, b := call(member, "GET", "/api/knowledge/huaduan/workflows", nil); code != 200 {
		t.Fatalf("workflows overview: %d %s", code, b)
	}
	// Workflow run without LLM returns 503, not 500
	if code, b := call(member, "POST", "/api/knowledge/huaduan/workflows/run", map[string]any{"workflow": "factory_triage", "input": map[string]any{"asset": "IH-101", "symptom": "高温"}}); code != 503 {
		t.Fatalf("workflow run without LLM: got %d (%s), want 503", code, b)
	}
	// NESTFUL tool-chain plan: FactoryEntityName -> ImpactPaths succeeds
	if code, b := call(member, "POST", "/api/knowledge/huaduan/workflows/plan-chain", map[string]any{
		"target_type": "ImpactPaths", "available_types": []string{"FactoryEntityName"},
	}); code != 200 || !bytes.Contains(b, []byte(`"found":true`)) && !bytes.Contains(b, []byte(`"found": true`)) {
		t.Fatalf("plan-chain FactoryEntityName->ImpactPaths: %d %s", code, b)
	}
	// Unknown /api/* route returns 404 JSON, not 200 HTML
	if code, b := call(member, "GET", "/api/does-not-exist", nil); code != 404 || !bytes.Contains(b, []byte(`"error"`)) {
		t.Fatalf("unknown /api route: %d %s", code, b)
	}
	if code, b := call(admin, "GET", "/api/knowledge/huaduan/executions/stats", nil); code != 200 {
		t.Fatalf("executions stats: %d %s", code, b)
	}
	if code, b := call(admin, "GET", "/api/knowledge/huaduan/executions/audit", nil); code != 200 {
		t.Fatalf("executions audit: %d %s", code, b)
	}
}

func TestPipelinesRoutesEndToEnd(t *testing.T) {
	if _, err := os.Stat("../engine/js/engine.js"); err != nil {
		t.Skip("engine bundle not built (npm run build:engine)")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(log)
	if err != nil {
		t.Fatal(err)
	}
	eng.Dir = t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); <-eng.Done })
	go eng.Run(ctx)

	kb, err := knowledge.Open(t.TempDir(), eng, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(kb.Close)

	ser, err := series.Open(t.TempDir(), series.RetentionFrom(config.Series{}), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ser.Close() })

	pipes, err := pipelines.Open(t.TempDir(), kb, ser, log)
	if err != nil {
		t.Fatal(err)
	}
	trail, _ := audit.Open(t.TempDir(), log)
	t.Cleanup(func() { trail.Close() })
	pipes.Audit = trail

	admin, ak := auth.NewToken("厂长", auth.Admin, []string{"huaduan"}, "")
	op, ok := auth.NewToken("值班长", auth.Operator, []string{"huaduan"}, "")
	member, mk := auth.NewToken("成员", auth.Member, []string{"huaduan"}, "")
	srv := &Server{Hub: tags.NewHub(), Engine: eng, Keys: keyring(t, "", ak, ok, mk), Audit: trail, Log: log, Knowledge: kb, Series: ser, Pipelines: pipes}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	call := func(token, method, path string, body any) (int, []byte) {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, r)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b
	}

	// Seed local SQLite source DB
	srcDB := filepath.Join(t.TempDir(), "mes.db")
	db, err := sql.Open("sqlite", srcDB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, _ = db.Exec(`CREATE TABLE work_orders (id TEXT PRIMARY KEY, part TEXT, updated_at TEXT)`)
	_, _ = db.Exec(`INSERT INTO work_orders VALUES ('WO-1', '曲轴毛坯', '2026-12-24T12:00:00Z')`)

	// RBAC: member reads overview, cannot create CDC
	if code, b := call(member, "GET", "/api/pipelines/huaduan", nil); code != 200 {
		t.Fatalf("overview: %d %s", code, b)
	}
	if code, _ := call(member, "POST", "/api/pipelines/huaduan/cdc", map[string]any{"name": "MES", "driver": "sqlite", "mode": "poll", "dsn": srcDB}); code != 403 {
		t.Fatalf("member should be forbidden from creating CDC: %d", code)
	}

	// Admin creates, introspects, signs, and operator syncs CDC
	if code, b := call(admin, "POST", "/api/pipelines/huaduan/cdc", map[string]any{"id": "mes-1", "name": "MES 工单", "driver": "sqlite", "mode": "poll", "dsn": srcDB, "every_minutes": 5}); code != 200 {
		t.Fatalf("create cdc: %d %s", code, b)
	}
	if code, b := call(admin, "POST", "/api/pipelines/huaduan/cdc/mes-1/introspect", nil); code != 200 {
		t.Fatalf("introspect: %d %s", code, b)
	}
	// Invalid masking action returns 400, not 500
	if code, b := call(admin, "PATCH", "/api/pipelines/huaduan/cdc/mes-1/plan", map[string]any{
		"changes": []map[string]any{{"table": "work_orders", "column": "part", "action": "bogus"}},
	}); code != 400 {
		t.Fatalf("invalid mask action: got %d (%s), want 400", code, b)
	}
	// Unsigned sync returns 409
	if code, _ := call(op, "POST", "/api/pipelines/huaduan/cdc/mes-1/sync", nil); code != 409 {
		t.Fatalf("expected 409 for unsigned sync, got %d", code)
	}
	if code, b := call(admin, "POST", "/api/pipelines/huaduan/cdc/mes-1/sign", nil); code != 200 {
		t.Fatalf("sign: %d %s", code, b)
	}
	if code, b := call(op, "POST", "/api/pipelines/huaduan/cdc/mes-1/sync", nil); code != 200 {
		t.Fatalf("sync: %d %s", code, b)
	}

	// Series policy & immediate digest
	if code, b := call(admin, "PUT", "/api/pipelines/huaduan/series", map[string]any{
		"digest":  map[string]any{"enabled": true, "every_minutes": 60, "window_hours": 1, "write_to_kb": true},
		"trigger": map[string]any{"enabled": true, "on_anomaly": true, "on_violation": true, "cooldown_minutes": 15, "auto_triage": false},
	}); code != 200 {
		t.Fatalf("series policy: %d %s", code, b)
	}
	if code, b := call(op, "POST", "/api/pipelines/huaduan/series/digest", nil); code != 200 {
		t.Fatalf("series digest: %d %s", code, b)
	}
	// Audit entry attributes manual digest to the operator caller, not visitor
	if code, b := call(admin, "GET", "/api/admin/audit?company=huaduan&limit=5", nil); code != 200 || !bytes.Contains(b, []byte(`"pipeline.series.digest"`)) || !bytes.Contains(b, []byte(`"role": "operator"`)) && !bytes.Contains(b, []byte(`"role":"operator"`)) {
		t.Fatalf("digest audit attribution: %d %s", code, b)
	}
}
