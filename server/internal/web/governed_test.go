package web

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

	"smartfactory/internal/athanor"
	"smartfactory/internal/auth"
	"smartfactory/internal/engine"
	"smartfactory/internal/tags"
)

type fakeGovernor struct {
	signedBy, hash string
	dsn            string
}

func (f *fakeGovernor) Status(string) (string, []athanor.DocStatus) {
	return "smartfactory-huaduan@2", []athanor.DocStatus{{ID: "d1", Title: "作业指导书", Version: 1, State: athanor.StateLoaded}}
}
func (f *fakeGovernor) ERP(context.Context, string) (athanor.ERPStatus, error) {
	return athanor.ERPStatus{Connected: f.dsn != "", Plan: &athanor.ERPPlan{ID: "plan_1", State: "draft", Hash: "h1", Source: "postgres://ro@db/erp"}}, nil
}
func (f *fakeGovernor) ConnectERP(_ context.Context, _, _, dsn, _ string) (athanor.ERPStatus, error) {
	f.dsn = dsn
	return f.ERP(context.Background(), "")
}
func (f *fakeGovernor) AmendERP(context.Context, string, []athanor.ERPChange, string) (athanor.ERPStatus, error) {
	return f.ERP(context.Background(), "")
}
func (f *fakeGovernor) SignERP(_ context.Context, _, hash, by string) (athanor.ERPStatus, error) {
	if hash != "h1" {
		return athanor.ERPStatus{}, athanor.ErrStaleHash
	}
	f.signedBy, f.hash = by, hash
	return f.ERP(context.Background(), "")
}
func (f *fakeGovernor) RunERP(context.Context, string, bool) (athanor.ERPRun, error) {
	return athanor.ERPRun{ID: "run_1", Rows: 21}, nil
}
func (f *fakeGovernor) SetERPEvery(string, int) error { return nil }
func (f *fakeGovernor) DisconnectERP(string) error    { f.dsn = ""; return nil }

func TestTheGovernedRoutesAreForAdministratorsAndNeverAnswerTheCredential(t *testing.T) {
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

	ad, ak := auth.NewToken("厂长", auth.Admin, []string{"huaduan"}, "")
	me, mk := auth.NewToken("计划员", auth.Member, []string{"huaduan"}, "")
	g := &fakeGovernor{}
	ts := httptest.NewServer((&Server{Hub: tags.NewHub(), Engine: eng, Keys: keyring(t, "", ak, mk), Log: log, Governance: g}).Handler())
	t.Cleanup(ts.Close)
	do := func(token, method, path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}

	code, body := do(me, "GET", "/api/library/huaduan/governance", "")
	var gov struct {
		Enabled    bool                `json:"enabled"`
		Vocabulary string              `json:"vocabulary"`
		Docs       []athanor.DocStatus `json:"docs"`
	}
	json.Unmarshal([]byte(body), &gov)
	if code != 200 || !gov.Enabled || gov.Vocabulary != "smartfactory-huaduan@2" || len(gov.Docs) != 1 {
		t.Fatalf("governance for a member = %d %s", code, body)
	}
	const dsn = `{"driver":"postgres","dsn":"postgres://ro:hunter2@db/erp","schema":"public"}`
	if code, _ := do(me, "POST", "/api/library/huaduan/erpdb", dsn); code != http.StatusForbidden {
		t.Fatalf("a member connected a database: %d", code)
	}
	if code, _ := do(me, "GET", "/api/library/huaduan/erpdb", ""); code != http.StatusForbidden {
		t.Fatalf("a member read the connection: %d", code)
	}
	code, body = do(ad, "POST", "/api/library/huaduan/erpdb", dsn)
	if code != 200 || strings.Contains(body, "hunter2") {
		t.Fatalf("connect = %d %s", code, body)
	}
	if code, _ := do(ad, "POST", "/api/library/huaduan/erpdb/sign", `{"hash":"old"}`); code != http.StatusConflict {
		t.Fatalf("a stale signature answered %d", code)
	}
	if code, _ := do(ad, "POST", "/api/library/huaduan/erpdb/sign", `{}`); code != http.StatusBadRequest {
		t.Fatalf("a signature over nothing answered %d", code)
	}
	if code, _ := do(ad, "POST", "/api/library/huaduan/erpdb/sign", `{"hash":"h1"}`); code != 200 || g.signedBy != "厂长" {
		t.Fatalf("sign = %d by %q", code, g.signedBy)
	}
	if code, _ := do(ad, "GET", "/api/library/nowhere/erpdb", ""); code != http.StatusNotFound {
		t.Fatalf("another company answered %d", code)
	}
}
