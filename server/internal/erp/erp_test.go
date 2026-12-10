package erp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"smartfactory/internal/engine"
)

func TestAtInputFromAndParseTime(t *testing.T) {
	doc := map[string]any{
		"data": map[string]any{
			"rows": []any{
				map[string]any{"no": "WO-100", "meta": map[string]any{"part": "FL-01"}},
			},
		},
	}
	if got := At(doc, "data.rows.0.no"); got != "WO-100" {
		t.Fatalf("At nested path = %#v, want WO-100", got)
	}
	if got := At(doc, "data.rows.0.meta.part"); got != "FL-01" {
		t.Fatalf("At nested map = %#v, want FL-01", got)
	}
	if got := At(doc, "data.rows.9.no"); got != nil {
		t.Fatalf("At out-of-bounds = %#v, want nil", got)
	}
	if got := At(doc, ""); got == nil {
		t.Fatal("At empty path should return root")
	}

	// ParseTime variants
	for _, s := range []string{
		"2026-10-20",
		"2026-10-20 17:30",
		"2026-10-20 17:30:00",
		"2026/10/20",
		"2026-10-20T09:30:00Z",
		"1792488600",
		"1792488600000",
	} {
		if _, err := ParseTime(s); err != nil {
			t.Errorf("ParseTime(%q) failed: %v", s, err)
		}
	}
	if _, err := ParseTime("not-a-date"); err == nil {
		t.Fatal("expected ParseTime to reject invalid string")
	}

	in, err := InputFrom(map[string]any{
		"no":       "  WO-200 ",
		"partNo":   "P-1",
		"qty":      "120.4",
		"price":    "55.5",
		"due":      "2026-11-15 18:00",
		"customer": "Acme",
	})
	if err != nil {
		t.Fatalf("InputFrom: %v", err)
	}
	if in.No != "WO-200" || in.Qty != 120 || in.Price != 55.5 || in.Due == nil {
		t.Fatalf("unexpected InputFrom result: %+v", in)
	}
	if _, err := InputFrom(map[string]any{"no": "WO-1", "qty": "abc"}); err == nil {
		t.Fatal("expected error for non-numeric qty")
	}
}

func TestConfigValidationSecretsAndRotate(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := New(st, nil, log)

	// Invalid pull URL & missing required field mappings
	bad := Config{
		Enabled: true,
		Pull: &Pull{
			URL:    "ftp://erp.local/orders",
			Method: "DELETE",
			Fields: map[string]string{"bogus": "x"},
			Every:  2000,
		},
		Notify: &Notify{URL: "bad-url"},
	}
	if probs := bad.Check(); len(probs) < 5 {
		t.Fatalf("expected >=5 validation problems, got %v", probs)
	}

	// First SetConfig generates a webhook signing secret
	good := Config{
		Enabled: true,
		Pull: &Pull{
			URL:     "http://erp.local/orders",
			Headers: map[string]string{"X-Api-Key": "top-secret"},
			Fields:  map[string]string{"no": "no", "qty": "qty", "line": "line"},
		},
		Notify: &Notify{URL: "http://erp.local/hook"},
	}
	secret1, err := svc.SetConfig("huaduan", good)
	if err != nil {
		t.Fatalf("SetConfig: %v", err)
	}
	if !strings.HasPrefix(secret1, "whsec_") {
		t.Fatalf("expected whsec_ secret, got %q", secret1)
	}

	// Subsequent SetConfig with empty header keeps old header value and old secret
	good.Pull.Headers["X-Api-Key"] = ""
	secret2, err := svc.SetConfig("huaduan", good)
	if err != nil {
		t.Fatalf("SetConfig update: %v", err)
	}
	if secret2 != "" {
		t.Fatalf("expected empty secret on update, got %q", secret2)
	}
	saved, _, err := svc.Config("huaduan")
	if err != nil {
		t.Fatal(err)
	}
	if saved.Pull.Headers["X-Api-Key"] != "top-secret" {
		t.Fatalf("expected header preserved, got %q", saved.Pull.Headers["X-Api-Key"])
	}
	if saved.Notify.Secret != secret1 {
		t.Fatalf("expected notify secret preserved, got %q", saved.Notify.Secret)
	}

	// RotateSecret issues a new secret
	rotated, err := svc.RotateSecret("huaduan")
	if err != nil {
		t.Fatalf("RotateSecret: %v", err)
	}
	if rotated == "" || rotated == secret1 {
		t.Fatalf("expected rotated secret to differ from %q, got %q", secret1, rotated)
	}
}

func TestNotifyHMACSignature(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := New(st, nil, log)

	const secret = "whsec_test_signing_key"
	var gotEvent, gotSig string
	var gotBody []byte
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEvent = r.Header.Get("X-SF-Event")
		gotSig = r.Header.Get("X-SF-Signature")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(ts.Close)

	svc.notify(context.Background(), "huaduan", Notify{URL: ts.URL, Secret: secret}, "order.done", Order{
		No: "WO-99", Qty: 50, Good: 49, Scrap: 1, Status: Done,
	})

	if gotEvent != "order.done" {
		t.Fatalf("X-SF-Event = %q, want order.done", gotEvent)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(gotBody)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig != wantSig {
		t.Fatalf("X-SF-Signature = %q, want %q", gotSig, wantSig)
	}
	_, status, err := svc.Config("huaduan")
	if err != nil {
		t.Fatal(err)
	}
	if status.Delivered != 1 || status.Failed != 0 || status.NotifyError != "" {
		t.Fatalf("unexpected notify status: %+v", status)
	}
}

func TestSubmitPlanCancelAndPull(t *testing.T) {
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

	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := New(st, eng, log)

	// Discover a valid plant & line from huaduan snapshot
	var snap struct {
		Plants []struct {
			ID    string `json:"id"`
			Lines []struct {
				ID string `json:"id"`
			} `json:"lines"`
		} `json:"plants"`
	}
	if err := json.Unmarshal([]byte(eng.Snapshot("huaduan")), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Plants) == 0 || len(snap.Plants[0].Lines) == 0 {
		t.Fatal("huaduan has no plants/lines")
	}
	plantID := snap.Plants[0].ID
	lineID := snap.Plants[0].Lines[0].ID

	// Submit valid, invalid-qty, and bad-line orders
	res := svc.Submit("huaduan", []Input{
		{No: "WO-1", Qty: 100, Plant: plantID, Line: lineID},
		{No: "WO-BAD-QTY", Qty: 0, Plant: plantID, Line: lineID},
		{No: "WO-BAD-LINE", Qty: 50, Plant: plantID, Line: "no-such-line"},
	}, "push")
	if !res[0].OK || res[0].Outcome != Created {
		t.Fatalf("WO-1 expected Created, got %+v", res[0])
	}
	if res[1].OK || res[1].Error == "" {
		t.Fatalf("WO-BAD-QTY expected error, got %+v", res[1])
	}
	if res[2].OK || res[2].Error == "" {
		t.Fatalf("WO-BAD-LINE expected routing error, got %+v", res[2])
	}

	// Idempotent resubmit
	again := svc.Submit("huaduan", []Input{{No: "WO-1", Qty: 100, Plant: plantID, Line: lineID}}, "push")
	if !again[0].OK || again[0].Outcome != Unchanged {
		t.Fatalf("WO-1 resubmit expected Unchanged, got %+v", again[0])
	}

	// ApplyPlan places WO-1 at seq=1 and holds WO-2 after submitting WO-2
	svc.Submit("huaduan", []Input{{No: "WO-2", Qty: 80, Plant: plantID, Line: lineID}}, "push")
	n, err := svc.ApplyPlan("huaduan", []Assign{{No: "WO-1", Plant: plantID, Line: lineID, Seq: 1}}, []string{"WO-2"})
	if err != nil || n != 2 {
		t.Fatalf("ApplyPlan n=%d err=%v, want n=2 nil", n, err)
	}
	o1, _ := st.Get("huaduan", "WO-1")
	o2, _ := st.Get("huaduan", "WO-2")
	if o1.Seq != 1 || o1.Hold {
		t.Fatalf("WO-1 plan state wrong: %+v", o1)
	}
	if !o2.Hold {
		t.Fatalf("WO-2 should be held: %+v", o2)
	}

	// Cancel WO-2
	cancelled, err := svc.Cancel("huaduan", "WO-2")
	if err != nil || cancelled == nil || cancelled.Status != Cancelled {
		t.Fatalf("Cancel WO-2 failed: %+v, %v", cancelled, err)
	}

	// Pull from mock ERP server (dry run first, then real pull)
	erpMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Token") != "erp-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"payload": map[string]any{
				"orders": []map[string]any{
					{"id": "ERP-10", "amount": 250, "p": plantID, "l": lineID},
					{"id": "ERP-BAD", "amount": -5, "p": plantID, "l": lineID},
				},
			},
		})
	}))
	t.Cleanup(erpMock.Close)

	if _, err := svc.SetConfig("huaduan", Config{
		Enabled: true,
		Pull: &Pull{
			URL:     erpMock.URL,
			Headers: map[string]string{"X-Token": "erp-secret"},
			Items:   "payload.orders",
			Fields:  map[string]string{"no": "id", "qty": "amount", "plant": "p", "line": "l"},
		},
	}); err != nil {
		t.Fatalf("SetConfig pull: %v", err)
	}

	dry, err := svc.Pull(ctx, "huaduan", true)
	if err != nil {
		t.Fatalf("Pull dry: %v", err)
	}
	if dry.Fetched != 2 || dry.Failed != 1 {
		t.Fatalf("unexpected dry pull: %+v", dry)
	}
	if got, _ := st.Get("huaduan", "ERP-10"); got != nil {
		t.Fatal("dry pull must not persist orders")
	}

	live, err := svc.Pull(ctx, "huaduan", false)
	if err != nil {
		t.Fatalf("Pull live: %v", err)
	}
	if live.Fetched != 2 || live.Created != 1 || live.Failed != 1 {
		t.Fatalf("unexpected live pull: %+v", live)
	}
	if got, _ := st.Get("huaduan", "ERP-10"); got == nil || got.Source != "pull" {
		t.Fatalf("expected ERP-10 stored with source=pull, got %+v", got)
	}
}
