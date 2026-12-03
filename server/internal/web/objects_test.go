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
	"strings"
	"testing"

	"smartfactory/internal/audit"
	"smartfactory/internal/auth"
	"smartfactory/internal/engine"
	"smartfactory/internal/objects"
	"smartfactory/internal/tags"
)

// An administrator defines a type, an operator keeps its records, a member reads them, another
// company's token sees nothing; the same is reachable by op name.
func TestObjectsAPI(t *testing.T) {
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
	trail, _ := audit.Open(t.TempDir(), log)
	t.Cleanup(func() { trail.Close() })
	objs, err := objects.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { objs.Close() })

	admin, ak := auth.NewToken("管理员", auth.Admin, []string{"huaduan"}, "")
	operator, ok := auth.NewToken("库管", auth.Operator, []string{"huaduan"}, "")
	member, mk := auth.NewToken("工艺员", auth.Member, []string{"huaduan"}, "")
	stranger, sk := auth.NewToken("别家", auth.Admin, []string{"hetian"}, "")
	srv := &Server{Hub: tags.NewHub(), Engine: eng, Keys: keyring(t, "", ak, ok, mk, sk), Audit: trail, Log: log, Objects: objs}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	do := func(token, method, path string, body any) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, rd)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}

	die := map[string]any{"name": "模具", "title": "no", "fields": []map[string]any{
		{"key": "no", "label": "编号", "kind": "text", "required": true},
		{"key": "life", "label": "设计寿命", "kind": "integer", "unit": "次"},
		{"key": "place", "label": "位置", "kind": "select", "options": []string{"在机", "在库"}},
	}}
	if code, out := do(operator, "PUT", "/api/objects/huaduan/types/die", die); code != 403 {
		t.Errorf("an operator defined a type: %d %s", code, out)
	}
	if code, out := do(admin, "PUT", "/api/objects/huaduan/types/die", die); code != 200 || !strings.Contains(out, `"id": "die"`) {
		t.Fatalf("define: %d %s", code, out)
	}
	if code, out := do(operator, "POST", "/api/objects/huaduan/records/die", map[string]any{"data": map[string]any{"no": "M-1", "place": "在外面"}}); code != 422 || !strings.Contains(out, "只能是") {
		t.Errorf("a bad record: %d %s", code, out)
	}
	code, out := do(operator, "POST", "/api/objects/huaduan/records/die", map[string]any{"id": "m1", "data": map[string]any{"no": "M-HP101-1", "life": 60000, "place": "在机"}})
	if code != 200 {
		t.Fatalf("create: %d %s", code, out)
	}
	if code, out := do(member, "PATCH", "/api/objects/huaduan/records/die/m1", map[string]any{"data": map[string]any{"place": "在库"}}); code != 403 {
		t.Errorf("a member wrote: %d %s", code, out)
	}
	if code, out := do(operator, "PATCH", "/api/objects/huaduan/records/die/m1", map[string]any{"data": map[string]any{"place": "在库"}}); code != 200 || !strings.Contains(out, `"place": "在库"`) {
		t.Errorf("update: %d %s", code, out)
	}
	if code, out := do(member, "GET", "/api/objects/huaduan/records/die?q=hp101", nil); code != 200 || !strings.Contains(out, `"total": 1`) {
		t.Errorf("read: %d %s", code, out)
	}
	if code, out := do(stranger, "GET", "/api/objects/huaduan/records/die", nil); code != 403 {
		t.Errorf("another company read: %d %s", code, out)
	}
	if code, out := do(admin, "DELETE", "/api/objects/huaduan/types/die", nil); code != 409 {
		t.Errorf("a type with records deleted: %d %s", code, out)
	}

	// by op name
	if code, out := do(member, "POST", "/api/ops/object_records", map[string]any{"company": "huaduan", "type": "die", "field": "place", "value": "在库"}); code != 200 || !strings.Contains(out, "M-HP101-1") {
		t.Errorf("op: %d %s", code, out)
	}
	if code, out := do(member, "POST", "/api/ops/object_records", map[string]any{"company": "huaduan", "typ": "die"}); code != 400 {
		t.Errorf("an op with a wrong argument: %d %s", code, out)
	}
	if code, out := do(member, "GET", "/api/ops", nil); code != 200 || !strings.Contains(out, `"name": "object_create"`) || !strings.Contains(out, `"write": true`) {
		t.Errorf("ops: %d %.300s", code, out)
	}

	if code, out := do(operator, "DELETE", "/api/objects/huaduan/records/die/m1", nil); code != 200 {
		t.Errorf("delete: %d %s", code, out)
	}
	if code, out := do(admin, "DELETE", "/api/objects/huaduan/types/die", nil); code != 200 {
		t.Errorf("delete type: %d %s", code, out)
	}
}
