package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"smartfactory/internal/agents"
	"smartfactory/internal/audit"
	"smartfactory/internal/auth"
	"smartfactory/internal/engine"
	"smartfactory/internal/knowledge"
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
	if code, b := call(admin, "GET", "/api/knowledge/huaduan/executions/stats", nil); code != 200 {
		t.Fatalf("executions stats: %d %s", code, b)
	}
	if code, b := call(admin, "GET", "/api/knowledge/huaduan/executions/audit", nil); code != 200 {
		t.Fatalf("executions audit: %d %s", code, b)
	}
}
