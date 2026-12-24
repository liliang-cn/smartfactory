package pipelines

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/liliang-cn/cortexdb/v2/pkg/connector"
	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"
	_ "modernc.org/sqlite"

	"smartfactory/internal/config"
	"smartfactory/internal/engine"
	"smartfactory/internal/knowledge"
	"smartfactory/internal/series"
	"smartfactory/internal/tags"
)

func TestCDCPollingMaskingSignAndCheckpointResume(t *testing.T) {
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

	// Seed a real SQLite ERP database with a PII column (phone).
	erpFile := filepath.Join(t.TempDir(), "erp.db")
	sdb, err := sql.Open("sqlite", erpFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sdb.Close() })
	for _, q := range []string{
		`CREATE TABLE erp_customers (id TEXT PRIMARY KEY, name TEXT, phone TEXT, updated_at TEXT)`,
		`INSERT INTO erp_customers (id, name, phone, updated_at) VALUES ('C001', '远岳动力', '13812345678', '2026-12-24T10:00:00Z')`,
	} {
		if _, err := sdb.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	svc, err := Open(t.TempDir(), kb, nil, log)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Save CDC config
	v, err := svc.SaveCDC(ctx, "huaduan", CDCInput{
		ID:           "erp-sqlite",
		Name:         "ERP 客户表增量",
		Driver:       "sqlite",
		Mode:         "poll",
		DSN:          erpFile,
		EveryMinutes: 5,
	})
	if err != nil {
		t.Fatalf("SaveCDC: %v", err)
	}
	if v.Signed || !strings.HasPrefix(v.Source, "sqlite://") {
		t.Fatalf("unexpected view: %+v", v)
	}

	// 2. Introspect schema -> unsigned plan with PII classified
	v, err = svc.IntrospectCDC(ctx, "huaduan", "erp-sqlite")
	if err != nil {
		t.Fatalf("IntrospectCDC: %v", err)
	}
	if v.Plan == nil || v.Signed {
		t.Fatalf("expected unsigned plan after introspect: %+v", v)
	}
	// Unsigned plan must be refused
	if _, err := svc.SyncCDCNow(ctx, "huaduan", "erp-sqlite"); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("expected ErrUnsigned, got %v", err)
	}

	// 3. Amend phone column explicitly to mask and company name to keep, sign, and sync
	v, err = svc.AmendCDCPlan(ctx, "huaduan", "erp-sqlite", []ColumnPatch{
		{Table: "erp_customers", Column: "name", Action: connector.ActionKeep, Reason: "企业名保留原值"},
		{Table: "erp_customers", Column: "phone", Action: connector.ActionMask, Reason: "客户电话脱敏"},
	})
	if err != nil {
		t.Fatalf("AmendCDCPlan: %v", err)
	}
	v, err = svc.SignCDCPlan(ctx, "huaduan", "erp-sqlite", "厂长")
	if err != nil || !v.Signed {
		t.Fatalf("SignCDCPlan: %+v %v", v, err)
	}
	v, err = svc.SyncCDCNow(ctx, "huaduan", "erp-sqlite")
	if err != nil {
		t.Fatalf("SyncCDCNow #1: %v", err)
	}
	if v.EventsTotal != 1 || v.Checkpoint == nil || v.Checkpoint.Cursor == "" {
		t.Fatalf("expected 1 synced event + checkpoint, got events=%d cp=%+v", v.EventsTotal, v.Checkpoint)
	}

	db, err := kb.DB("huaduan")
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.GetKnowledge(ctx, cortexdb.KnowledgeGetRequest{KnowledgeID: "C001"})
	if err != nil {
		t.Fatalf("GetKnowledge C001: %v", err)
	}
	if strings.Contains(got.Knowledge.Content, "13812345678") {
		t.Fatalf("raw phone PII leaked into CortexDB: %q", got.Knowledge.Content)
	}
	if !strings.Contains(got.Knowledge.Content, "远岳动力") {
		t.Fatalf("missing kept company name: %q", got.Knowledge.Content)
	}

	// 4. Second sync with no DB changes processes 0 events
	v2, err := svc.SyncCDCNow(ctx, "huaduan", "erp-sqlite")
	if err != nil || v2.EventsTotal != 1 {
		t.Fatalf("SyncCDCNow #2 (idle): events=%d err=%v", v2.EventsTotal, err)
	}

	// 5. Update row cursor and sync -> incremental resume picks up change
	if _, err := sdb.Exec(`UPDATE erp_customers SET name='远岳动力（已升级）', updated_at='2026-12-24T11:00:00Z' WHERE id='C001'`); err != nil {
		t.Fatal(err)
	}
	v3, err := svc.SyncCDCNow(ctx, "huaduan", "erp-sqlite")
	if err != nil || v3.EventsTotal != 2 {
		t.Fatalf("SyncCDCNow #3 (updated): events=%d err=%v", v3.EventsTotal, err)
	}
	got2, err := db.GetKnowledge(ctx, cortexdb.KnowledgeGetRequest{KnowledgeID: "C001"})
	if err != nil || !strings.Contains(got2.Knowledge.Content, "已升级") {
		t.Fatalf("updated row not reflected in CortexDB: %+v err=%v", got2, err)
	}
}

func TestSeriesDigestAndRealtimeTriggerWithCooldown(t *testing.T) {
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

	ser, err := series.Open(t.TempDir(), series.RetentionFrom(config.Series{}), log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ser.Close() })

	now := time.Now().Truncate(time.Minute)
	// Record a 10-minute fault stop on IH-101 in the time-series store.
	ser.Start(ctx)
	ser.Add(tags.Tag{Company: "huaduan", Plant: "p1", Asset: "IH-101", Field: "state", Value: "fault", Source: "plc", At: now.Add(-15 * time.Minute)})
	ser.Add(tags.Tag{Company: "huaduan", Plant: "p1", Asset: "IH-101", Field: "fault", Value: "冷却水压低", Source: "plc", At: now.Add(-15 * time.Minute)})
	ser.Add(tags.Tag{Company: "huaduan", Plant: "p1", Asset: "IH-101", Field: "state", Value: "running", Source: "plc", At: now.Add(-5 * time.Minute)})
	ser.Flush()

	svc, err := Open(t.TempDir(), kb, ser, log)
	if err != nil {
		t.Fatal(err)
	}
	svc.Now = func() time.Time { return now }

	// Seed an operational experience for IH-101 so the realtime trigger recalls it.
	if _, err := kb.SaveExperience(ctx, "huaduan", cortexdb.AgentExperience{
		TaskType:    "anomaly_triage",
		ActionTaken: "清洗冷却水滤芯",
		Outcome:     "success",
		Lesson:      "IH-101 温度突升优先查冷却水滤芯压差",
		Confidence:  0.9,
		Provenance:  "curated",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Run time-series digest and verify CortexDB knowledge write
	if _, err := svc.SetSeriesPolicy("huaduan", SeriesPolicy{
		Digest:  DigestPolicy{Enabled: true, EveryMinutes: 60, WindowHours: 1, WriteToKB: true},
		Trigger: TriggerPolicy{Enabled: true, OnAnomaly: true, OnViolation: true, CooldownMinutes: 30, AutoTriage: true},
	}); err != nil {
		t.Fatal(err)
	}
	run, err := svc.RunSeriesDigest(ctx, "huaduan")
	if err != nil {
		t.Fatalf("RunSeriesDigest: %v", err)
	}
	if run.Machines != 1 || run.StopMinutes < 9 || run.KnowledgeID == "" {
		t.Fatalf("unexpected digest run: %+v", run)
	}
	db, _ := kb.DB("huaduan")
	saved, err := db.GetKnowledge(ctx, cortexdb.KnowledgeGetRequest{KnowledgeID: run.KnowledgeID})
	if err != nil || !strings.Contains(saved.Knowledge.Content, "IH-101") {
		t.Fatalf("digest not saved to CortexDB: %+v err=%v", saved, err)
	}

	// 2. Real-time trigger invokes Triage callback once and suppresses duplicate during cooldown
	triageCalls := 0
	svc.Triage = func(_ context.Context, company, asset, symptom string) (string, string, error) {
		triageCalls++
		return "wf-123", "根因疑似冷却水压差高", nil
	}
	ev1 := svc.HandleTriggerSync(ctx, TriggerInput{Company: "huaduan", Kind: "anomaly", Plant: "p1", Asset: "IH-101", Symptom: "温度偏高 3.5σ"})
	if ev1 == nil || ev1.Action != "triage" || ev1.WorkflowID != "wf-123" || ev1.MatchedExperiences == 0 || triageCalls != 1 {
		t.Fatalf("unexpected first trigger event: %+v calls=%d", ev1, triageCalls)
	}
	// Duplicate within cooldown window must be suppressed
	ev2 := svc.HandleTriggerSync(ctx, TriggerInput{Company: "huaduan", Kind: "anomaly", Plant: "p1", Asset: "IH-101", Symptom: "温度偏高 3.6σ"})
	if ev2 != nil || triageCalls != 1 {
		t.Fatalf("expected cooldown suppression, got ev2=%+v calls=%d", ev2, triageCalls)
	}
}

func TestCDCTableStorageAndReadOnlySQLQuery(t *testing.T) {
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

	// Seed SQLite ERP database with multiple rows, numeric column (amount), and PII (phone).
	erpFile := filepath.Join(t.TempDir(), "erp_orders.db")
	sdb, err := sql.Open("sqlite", erpFile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sdb.Close() })
	for _, q := range []string{
		`CREATE TABLE erp_orders (id TEXT PRIMARY KEY, customer TEXT, phone TEXT, qty INTEGER, amount REAL, updated_at TEXT)`,
		`INSERT INTO erp_orders (id, customer, phone, qty, amount, updated_at) VALUES ('O001', '远岳动力', '13812345678', 10, 1200.5, '2026-12-24T09:00:00Z')`,
		`INSERT INTO erp_orders (id, customer, phone, qty, amount, updated_at) VALUES ('O002', '华锻重工', '13987654321', 25, 3800.0, '2026-12-24T09:05:00Z')`,
		`INSERT INTO erp_orders (id, customer, phone, qty, amount, updated_at) VALUES ('O003', '远岳动力', '13711112222', 15, 2500.5, '2026-12-24T09:10:00Z')`,
	} {
		if _, err := sdb.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	svc, err := Open(t.TempDir(), kb, nil, log)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.SaveCDC(ctx, "huaduan", CDCInput{
		ID: "erp-orders", Name: "ERP 订单同步", Driver: "sqlite", Mode: "poll", DSN: erpFile, EveryMinutes: 5,
	}); err != nil {
		t.Fatalf("SaveCDC: %v", err)
	}
	if _, err := svc.IntrospectCDC(ctx, "huaduan", "erp-orders"); err != nil {
		t.Fatalf("IntrospectCDC: %v", err)
	}
	if _, err := svc.AmendCDCPlan(ctx, "huaduan", "erp-orders", []ColumnPatch{
		{Table: "erp_orders", Column: "customer", Action: connector.ActionKeep},
		{Table: "erp_orders", Column: "phone", Action: connector.ActionMask},
		{Table: "erp_orders", Column: "qty", Action: connector.ActionKeep},
		{Table: "erp_orders", Column: "amount", Action: connector.ActionKeep},
	}); err != nil {
		t.Fatalf("AmendCDCPlan: %v", err)
	}
	if _, err := svc.SignCDCPlan(ctx, "huaduan", "erp-orders", "厂长"); err != nil {
		t.Fatalf("SignCDCPlan: %v", err)
	}
	if _, err := svc.SyncCDCNow(ctx, "huaduan", "erp-orders"); err != nil {
		t.Fatalf("SyncCDCNow #1: %v", err)
	}

	// 1. ListCDCTables must include erp_orders with 3 rows and typed columns.
	tables, err := svc.ListCDCTables(ctx, "huaduan")
	if err != nil {
		t.Fatalf("ListCDCTables: %v", err)
	}
	if len(tables) != 1 || tables[0].Name != "erp_orders" || tables[0].RowCount != 3 {
		t.Fatalf("unexpected CDC tables: %+v", tables)
	}

	// 2. QueryCDCTable returns exact SQL aggregations.
	agg, err := svc.QueryCDCTable(ctx, "huaduan", `SELECT COUNT(*) AS cnt, SUM(qty) AS total_qty, SUM(amount) AS total_amt FROM erp_orders`, 10)
	if err != nil {
		t.Fatalf("QueryCDCTable agg: %v", err)
	}
	if agg.RowCount != 1 || len(agg.Rows[0]) != 3 {
		t.Fatalf("unexpected agg result: %+v", agg)
	}
	if agg.Rows[0][0] != int64(3) || agg.Rows[0][1] != int64(50) || agg.Rows[0][2] != float64(7501.0) {
		t.Fatalf("unexpected agg numbers: %#v", agg.Rows[0])
	}

	// 3. PII column (phone) must remain masked in the imported SQLite table!
	phones, err := svc.QueryCDCTable(ctx, "huaduan", `SELECT id, phone FROM erp_orders ORDER BY id`, 10)
	if err != nil {
		t.Fatalf("QueryCDCTable phones: %v", err)
	}
	for _, row := range phones.Rows {
		p := row[1].(string)
		if strings.Contains(p, "13812345678") || strings.Contains(p, "13987654321") || strings.Contains(p, "13711112222") {
			t.Fatalf("raw phone PII leaked into imported SQLite table: %#v", row)
		}
	}

	// 4. Incremental update preserves untouched rows and updates the changed row.
	if _, err := sdb.Exec(`UPDATE erp_orders SET qty = 20, amount = 2200.5, updated_at = '2026-12-24T10:00:00Z' WHERE id = 'O001'`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncCDCNow(ctx, "huaduan", "erp-orders"); err != nil {
		t.Fatalf("SyncCDCNow #2: %v", err)
	}
	agg2, err := svc.QueryCDCTable(ctx, "huaduan", `SELECT COUNT(*), SUM(qty), SUM(amount) FROM erp_orders`, 10)
	if err != nil {
		t.Fatalf("QueryCDCTable after update: %v", err)
	}
	if agg2.Rows[0][0] != int64(3) || agg2.Rows[0][1] != int64(60) || agg2.Rows[0][2] != float64(8501.0) {
		t.Fatalf("unexpected agg after incremental update: %#v", agg2.Rows[0])
	}

	// 5. Write/DDL SQL must be refused.
	if _, err := svc.QueryCDCTable(ctx, "huaduan", `DELETE FROM erp_orders`, 10); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid on DELETE, got %v", err)
	}
}

func TestWebhookNotificationsFormatsAndHMAC(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := Open(t.TempDir(), nil, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	svc.webhookBackoff = 10 * time.Millisecond

	type capturedReq struct {
		headers http.Header
		body    []byte
	}
	var (
		mu       sync.Mutex
		received []capturedReq
		failOnce atomic.Bool
	)
	notifyCh := make(chan capturedReq, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if failOnce.Swap(false) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("temporary outage"))
			return
		}
		rec := capturedReq{headers: r.Header.Clone(), body: b}
		mu.Lock()
		received = append(received, rec)
		mu.Unlock()
		notifyCh <- rec
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	const secret = "test-webhook-hmac-secret"

	// 1. Save generic webhook with secret -> verify redacted view & Overview never leaks secret
	view, err := svc.SaveWebhook("huaduan", WebhookInput{
		Enabled:        true,
		URL:            srv.URL,
		Format:         "generic",
		Secret:         secret,
		OnTrigger:      true,
		OnDigest:       true,
		OnGuardPending: true,
	})
	if err != nil {
		t.Fatalf("SaveWebhook generic: %v", err)
	}
	if !view.HasSecret || !view.Enabled || view.Format != "generic" {
		t.Fatalf("unexpected webhook view: %+v", view)
	}
	ov := svc.Overview(t.Context(), "huaduan")
	ovJSON, _ := json.Marshal(ov)
	if strings.Contains(string(ovJSON), secret) {
		t.Fatalf("raw webhook secret leaked in Overview JSON: %s", string(ovJSON))
	}
	if !ov.Webhook.HasSecret {
		t.Fatalf("expected Overview.Webhook.HasSecret=true")
	}

	// Empty secret on subsequent PUT must preserve existing secret!
	view2, err := svc.SaveWebhook("huaduan", WebhookInput{
		Enabled:        true,
		URL:            srv.URL,
		Format:         "generic",
		Secret:         "",
		OnTrigger:      true,
		OnDigest:       true,
		OnGuardPending: true,
	})
	if err != nil || !view2.HasSecret {
		t.Fatalf("empty secret did not preserve existing secret: %+v err=%v", view2, err)
	}

	// 2. TestWebhook sends generic JSON with valid X-SF-Signature HMAC-SHA256
	if err := svc.TestWebhook(t.Context(), "huaduan"); err != nil {
		t.Fatalf("TestWebhook generic: %v", err)
	}
	req := <-notifyCh
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(req.body)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig := req.headers.Get("X-SF-Signature"); gotSig != wantSig {
		t.Fatalf("HMAC mismatch: got %q want %q", gotSig, wantSig)
	}
	var genericPayload map[string]any
	if err := json.Unmarshal(req.body, &genericPayload); err != nil {
		t.Fatalf("unmarshal generic payload: %v", err)
	}
	if genericPayload["event"] != "test" || genericPayload["company"] != "huaduan" {
		t.Fatalf("unexpected generic payload: %+v", genericPayload)
	}

	// 3. TestWebhook returns error when server responds with HTTP 500
	failOnce.Store(true)
	if err := svc.TestWebhook(t.Context(), "huaduan"); err == nil {
		t.Fatalf("expected TestWebhook error on HTTP 500")
	}

	// 4. NotifyGuardPending delivers asynchronously AND retries past transient 500
	failOnce.Store(true)
	svc.NotifyGuardPending("huaduan", "p1", "IH-101", "准备写入温度设定值 820°C，待审批")
	select {
	case req = <-notifyCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for NotifyGuardPending webhook")
	}
	var guardPayload map[string]any
	if err := json.Unmarshal(req.body, &guardPayload); err != nil {
		t.Fatal(err)
	}
	if guardPayload["event"] != "guard_pending" || !strings.Contains(guardPayload["body"].(string), "820°C") {
		t.Fatalf("unexpected guard_pending payload: %+v", guardPayload)
	}
	svc.wg.Wait()

	// 5. Verify wecom markdown payload
	if _, err := svc.SaveWebhook("huaduan", WebhookInput{
		Enabled: true, URL: srv.URL, Format: "wecom", OnTrigger: true, OnDigest: true, OnGuardPending: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.TestWebhook(t.Context(), "huaduan"); err != nil {
		t.Fatalf("TestWebhook wecom: %v", err)
	}
	req = <-notifyCh
	var wecom map[string]any
	if err := json.Unmarshal(req.body, &wecom); err != nil {
		t.Fatal(err)
	}
	if wecom["msgtype"] != "markdown" {
		t.Fatalf("unexpected wecom payload: %+v", wecom)
	}
	md, _ := wecom["markdown"].(map[string]any)
	if !strings.Contains(md["content"].(string), "SmartFactory") {
		t.Fatalf("unexpected wecom markdown content: %+v", md)
	}

	// 6. Verify dingtalk markdown payload
	if _, err := svc.SaveWebhook("huaduan", WebhookInput{
		Enabled: true, URL: srv.URL, Format: "dingtalk", OnTrigger: true, OnDigest: true, OnGuardPending: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.TestWebhook(t.Context(), "huaduan"); err != nil {
		t.Fatalf("TestWebhook dingtalk: %v", err)
	}
	req = <-notifyCh
	var ding map[string]any
	if err := json.Unmarshal(req.body, &ding); err != nil {
		t.Fatal(err)
	}
	if ding["msgtype"] != "markdown" {
		t.Fatalf("unexpected dingtalk payload: %+v", ding)
	}
	dmd, _ := ding["markdown"].(map[string]any)
	if dmd["title"] == "" || !strings.Contains(dmd["text"].(string), "SmartFactory") {
		t.Fatalf("unexpected dingtalk markdown: %+v", dmd)
	}

	// 7. Verify feishu post payload
	if _, err := svc.SaveWebhook("huaduan", WebhookInput{
		Enabled: true, URL: srv.URL, Format: "feishu", OnTrigger: true, OnDigest: true, OnGuardPending: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.TestWebhook(t.Context(), "huaduan"); err != nil {
		t.Fatalf("TestWebhook feishu: %v", err)
	}
	req = <-notifyCh
	var feishu map[string]any
	if err := json.Unmarshal(req.body, &feishu); err != nil {
		t.Fatal(err)
	}
	if feishu["msg_type"] != "post" {
		t.Fatalf("unexpected feishu payload: %+v", feishu)
	}
	content, _ := feishu["content"].(map[string]any)
	post, _ := content["post"].(map[string]any)
	zh, _ := post["zh_cn"].(map[string]any)
	if zh["title"] == "" {
		t.Fatalf("unexpected feishu post content: %+v", feishu)
	}

	// 8. Verify invalid URL and format are rejected
	if _, err := svc.SaveWebhook("huaduan", WebhookInput{Enabled: true, URL: "ftp://example.com", Format: "generic"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for ftp URL, got %v", err)
	}
	if _, err := svc.SaveWebhook("huaduan", WebhookInput{Enabled: true, URL: srv.URL, Format: "slack"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for unsupported format, got %v", err)
	}
}
