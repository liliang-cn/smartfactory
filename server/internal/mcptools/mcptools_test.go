package mcptools

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"
	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"smartfactory/internal/audit"
	"smartfactory/internal/auth"
	"smartfactory/internal/engine"
	"smartfactory/internal/knowledge"
	"smartfactory/internal/objects"
	"smartfactory/internal/tags"
)

func reqWithWho(w auth.Who) *mcp.CallToolRequest {
	return &mcp.CallToolRequest{
		Extra: &mcp.RequestExtra{
			TokenInfo: &mcpauth.TokenInfo{
				UserID: w.Key,
				Extra:  map[string]any{"who": w},
			},
		},
	}
}

func TestGuardEverywhereAndVisibleSources(t *testing.T) {
	type in struct{ Company string }
	okHandler := func(_ context.Context, _ *mcp.CallToolRequest, _ in) (*mcp.CallToolResult, string, error) {
		return nil, "ok", nil
	}

	// who() defaults to Anonymous when missing
	if w := who(nil); w.Role != auth.Visitor {
		t.Fatalf("who(nil) role = %v, want visitor", w.Role)
	}

	memberH := guard(auth.Member, func(x in) string { return x.Company }, okHandler)
	opGlobal := guard(auth.Operator, nil, okHandler)
	adminAll := everywhere(auth.Admin, okHandler)

	visitor := auth.Anonymous
	memberHuaduan := auth.Who{Name: "小李", Role: auth.Member, Companies: []string{"huaduan"}, Key: "k1"}
	adminHuaduan := auth.Who{Name: "华锻管理", Role: auth.Admin, Companies: []string{"huaduan"}, Key: "k2"}
	adminEvery := auth.Who{Name: "总管", Role: auth.Admin, Companies: nil, Key: "k3"}

	// Visitor denied
	if _, _, err := memberH(context.Background(), reqWithWho(visitor), in{"huaduan"}); err == nil {
		t.Fatal("visitor should be denied member tool")
	}
	// Member allowed on own company, denied on another company
	if _, out, err := memberH(context.Background(), reqWithWho(memberHuaduan), in{"huaduan"}); err != nil || out != "ok" {
		t.Fatalf("member own company: out=%q err=%v", out, err)
	}
	if _, _, err := memberH(context.Background(), reqWithWho(memberHuaduan), in{"hetian"}); err == nil || !strings.Contains(err.Error(), "does not cover") {
		t.Fatalf("expected scope error for cross-company call, got %v", err)
	}
	// Role-only guard (company == nil)
	if _, _, err := opGlobal(context.Background(), reqWithWho(memberHuaduan), in{}); err == nil {
		t.Fatal("member should fail operator global guard")
	}
	if _, out, err := opGlobal(context.Background(), reqWithWho(adminHuaduan), in{}); err != nil || out != "ok" {
		t.Fatalf("admin should pass operator global guard: out=%q err=%v", out, err)
	}
	// everywhere() rejects single-company admin, accepts all-company admin
	if _, _, err := adminAll(context.Background(), reqWithWho(adminHuaduan), in{}); err == nil {
		t.Fatal("single-company admin should fail everywhere guard")
	}
	if _, out, err := adminAll(context.Background(), reqWithWho(adminEvery), in{}); err != nil || out != "ok" {
		t.Fatalf("all-company admin should pass everywhere guard: out=%q err=%v", out, err)
	}

	// visibleSources filters targets by company scope
	srcs := []tags.SourceStatus{
		{Name: "plc-shared", Targets: []string{"huaduan/p1/HP-101", "hetian/p1/MX-01"}},
		{Name: "plc-other", Targets: []string{"hetian/p1/MX-02"}},
	}
	vis := visibleSources(memberHuaduan, srcs)
	if len(vis) != 1 || vis[0].Name != "plc-shared" || len(vis[0].Targets) != 1 || vis[0].Targets[0] != "huaduan/p1/HP-101" {
		t.Fatalf("unexpected visibleSources for scoped member: %+v", vis)
	}
	if all := visibleSources(adminEvery, srcs); len(all) != 2 {
		t.Fatalf("expected all 2 sources for global admin, got %d", len(all))
	}
}

type bearerRT struct{ token string }

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c := r.Clone(r.Context())
	c.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(c)
}

func TestCoreMCPToolsEndToEnd(t *testing.T) {
	if _, err := os.Stat("../engine/js/engine.js"); err != nil {
		t.Skip("engine bundle not built (npm run build:engine)")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); <-eng.Done })
	go eng.Run(ctx)

	trail, err := audit.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { trail.Close() })

	hub := tags.NewHub()
	hub.Source("mqtt-1", "mqtt", "mqtt://127.0.0.1:1883", 1)
	hub.Publish(tags.Tag{Company: "huaduan", Plant: "p1", Asset: "HP-101", Field: "temp", Value: 75.5, Source: "mqtt-1"})

	ms := New(hub, eng, "test", trail, nil)
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return ms }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, DisableLocalhostProtection: true,
	})

	tokens := map[string]auth.Who{
		"tok-member": {Name: "华锻成员", Role: auth.Member, Companies: []string{"huaduan"}, Key: "m1"},
		"tok-op":     {Name: "华锻操作员", Role: auth.Operator, Companies: []string{"huaduan"}, Key: "o1"},
	}
	verify := func(_ context.Context, tok string, _ *http.Request) (*mcpauth.TokenInfo, error) {
		w, ok := tokens[tok]
		if !ok {
			return nil, mcpauth.ErrInvalidToken
		}
		return &mcpauth.TokenInfo{UserID: w.Key, Extra: map[string]any{"who": w}}, nil
	}
	ts := httptest.NewServer(mcpauth.RequireBearerToken(verify, &mcpauth.RequireBearerTokenOptions{AllowMissingExpiration: true})(mcpHandler))
	t.Cleanup(ts.Close)

	call := func(tok, tool string, args map[string]any) (map[string]any, string) {
		t.Helper()
		cl := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		sess, err := cl.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:             ts.URL,
			HTTPClient:           &http.Client{Transport: bearerRT{tok}},
			DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			t.Fatalf("connect %s: %v", tool, err)
		}
		defer sess.Close()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("CallTool %s: %v", tool, err)
		}
		if res.IsError {
			var sb strings.Builder
			for _, c := range res.Content {
				if tc, ok := c.(*mcp.TextContent); ok {
					sb.WriteString(tc.Text)
				}
			}
			return nil, sb.String()
		}
		var out map[string]any
		b, _ := json.Marshal(res.StructuredContent)
		json.Unmarshal(b, &out)
		return out, ""
	}

	// 1. list_sites returns only the caller's scoped company
	sites, errText := call("tok-member", "list_sites", map[string]any{})
	if errText != "" {
		t.Fatalf("list_sites error: %s", errText)
	}
	companies, _ := sites["companies"].([]any)
	if len(companies) != 1 {
		t.Fatalf("scoped member should see 1 company, got %d: %+v", len(companies), companies)
	}
	first := companies[0].(map[string]any)
	if first["id"] != "huaduan" {
		t.Fatalf("expected huaduan, got %v", first["id"])
	}
	plants := first["plants"].([]any)
	plantID := plants[0].(map[string]any)["id"].(string)

	// 2. plant_status succeeds for huaduan, fails for another company
	status, errText := call("tok-member", "plant_status", map[string]any{"company": "huaduan", "plant": plantID})
	if errText != "" || status["plant"] == "" {
		t.Fatalf("plant_status huaduan failed: %+v / %s", status, errText)
	}
	if _, errText := call("tok-member", "plant_status", map[string]any{"company": "hetian", "plant": "p1"}); !strings.Contains(errText, "does not cover") {
		t.Fatalf("expected cross-company denial, got %q", errText)
	}

	// 3. send_command denied for member, allowed for operator (and invalid command rejected)
	if _, errText := call("tok-member", "send_command", map[string]any{"company": "huaduan", "plant": plantID, "asset": "HP-101", "command": "stop"}); !strings.Contains(errText, "operator") {
		t.Fatalf("expected member denied send_command, got %q", errText)
	}
	if _, errText := call("tok-op", "send_command", map[string]any{"company": "huaduan", "plant": plantID, "asset": "HP-101", "command": "self_destruct"}); errText == "" {
		t.Fatal("expected unknown command to be rejected")
	}
}

func TestOpsAndKnowledgeHarnessMCPTools(t *testing.T) {
	if _, err := os.Stat("../engine/js/engine.js"); err != nil {
		t.Skip("engine bundle not built (npm run build:engine)")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); <-eng.Done })
	go eng.Run(ctx)

	kb, err := knowledge.Open(t.TempDir(), eng, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { kb.Close() })
	if err := kb.SyncProcess(ctx, "huaduan"); err != nil {
		t.Fatal(err)
	}

	objs, err := objects.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { objs.Close() })
	if err := objs.Seed("huaduan", objects.SeedOf("huaduan")); err != nil {
		t.Fatal(err)
	}

	ms := New(tags.NewHub(), eng, "test", nil, nil)
	AddOps(ms, []OpTool{
		{
			Name:        "object_types",
			Description: "List company object types",
			Call: func(_ context.Context, w auth.Who, raw json.RawMessage) (any, error) {
				var in struct {
					Company string `json:"company"`
				}
				if err := json.Unmarshal(raw, &in); err != nil {
					return nil, err
				}
				if !w.Can(in.Company, auth.Member) {
					return nil, os.ErrPermission
				}
				return objs.Types(in.Company)
			},
		},
	})
	AddKnowledgeHarness(ms, KnowledgeHarness{
		Health: func(ctx context.Context, _ auth.Who, company string) (*cortexdb.GraphHealthReport, error) {
			return kb.Health(ctx, company)
		},
		Paths: func(ctx context.Context, _ auth.Who, company string, names []string, opts knowledge.PathOptions) (*cortexdb.ToolSearchPathsResponse, error) {
			return kb.SearchPaths(ctx, company, names, opts)
		},
		Expand: func(ctx context.Context, _ auth.Who, company string, names []string, maxHops, limit int, boundary *cortexdb.GraphBoundary) (*cortexdb.ToolExpandGraphResponse, error) {
			return kb.Expand(ctx, company, names, maxHops, limit, boundary)
		},
		RecallExperiences: func(ctx context.Context, _ auth.Who, company string, req cortexdb.ExperienceRecallRequest) (*cortexdb.ExperienceRecallResponse, error) {
			return kb.RecallExperiences(ctx, company, req)
		},
		SaveExperience: func(ctx context.Context, _ auth.Who, _, company string, exp cortexdb.AgentExperience) (*cortexdb.AgentExperience, error) {
			return kb.SaveExperience(ctx, company, exp)
		},
	})

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return ms }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, DisableLocalhostProtection: true,
	})
	tokens := map[string]auth.Who{
		"tok-member": {Name: "华锻成员", Role: auth.Member, Companies: []string{"huaduan"}, Key: "m1"},
	}
	verify := func(_ context.Context, tok string, _ *http.Request) (*mcpauth.TokenInfo, error) {
		w, ok := tokens[tok]
		if !ok {
			return nil, mcpauth.ErrInvalidToken
		}
		return &mcpauth.TokenInfo{UserID: w.Key, Extra: map[string]any{"who": w}}, nil
	}
	ts := httptest.NewServer(mcpauth.RequireBearerToken(verify, &mcpauth.RequireBearerTokenOptions{AllowMissingExpiration: true})(mcpHandler))
	t.Cleanup(ts.Close)

	callText := func(tool string, args map[string]any) (string, bool) {
		t.Helper()
		cl := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		sess, err := cl.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:             ts.URL,
			HTTPClient:           &http.Client{Transport: bearerRT{"tok-member"}},
			DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			t.Fatalf("connect %s: %v", tool, err)
		}
		defer sess.Close()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("CallTool %s: %v", tool, err)
		}
		var sb strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				sb.WriteString(tc.Text)
			}
		}
		return sb.String(), res.IsError
	}

	// 1. Custom records op via AddOps
	if text, isErr := callText("object_types", map[string]any{"company": "huaduan"}); isErr || !strings.Contains(text, `"die"`) {
		t.Fatalf("object_types: isErr=%v text=%s", isErr, text)
	}
	if _, isErr := callText("object_types", map[string]any{"company": "hetian"}); !isErr {
		t.Fatal("expected cross-company object_types to fail")
	}

	// 2. Knowledge health, paths, expand
	if text, isErr := callText("knowledge_health", map[string]any{"company": "huaduan"}); isErr || !strings.Contains(text, `"healthy"`) {
		t.Fatalf("knowledge_health: isErr=%v text=%s", isErr, text)
	}
	if text, isErr := callText("knowledge_paths", map[string]any{"company": "huaduan", "names": []string{"IH-101", "中频感应加热炉"}}); isErr || !strings.Contains(text, `"paths"`) {
		t.Fatalf("knowledge_paths: isErr=%v text=%s", isErr, text)
	}
	if text, isErr := callText("knowledge_expand", map[string]any{"company": "huaduan", "names": []string{"IH-101"}, "stop_node_types": []string{"plant"}}); isErr || !strings.Contains(text, `"nodes"`) {
		t.Fatalf("knowledge_expand: isErr=%v text=%s", isErr, text)
	}

	// 3. Experience save & recall
	if text, isErr := callText("experience_save", map[string]any{
		"company": "huaduan", "task_type": "anomaly_triage", "action_taken": "清洗冷却水滤芯",
		"outcome": "success", "lesson": "IH-101 温度波动优先查水压差",
	}); isErr || !strings.Contains(text, "滤芯") {
		t.Fatalf("experience_save: isErr=%v text=%s", isErr, text)
	}
	if text, isErr := callText("experience_recall", map[string]any{"company": "huaduan", "query": "IH-101 水压差"}); isErr || !strings.Contains(text, "水压差") {
		t.Fatalf("experience_recall: isErr=%v text=%s", isErr, text)
	}
}
