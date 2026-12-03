package athanor

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestARowIsReadOutOfItsIRI(t *testing.T) {
	for iri, want := range map[string][2]string{
		"urn:cortexdb:products:products:QZ-B20-4":     {"products", "QZ-B20-4"},
		"urn:cortexdb:plan_1:sales_orders:SO-1":       {"sales_orders", "SO-1"},
		"urn:cortexdb:order_lines:order_lines:SO-1|3": {"order_lines", "SO-1|3"},
		"urn:cortexdb:shipments:shipments:SH:26:01":   {"shipments", "SH:26:01"},
	} {
		table, key, ok := rowOf(iri)
		if !ok || table != want[0] || key != want[1] {
			t.Errorf("rowOf(%s) = %s %s %v", iri, table, key, ok)
		}
	}
	for _, bad := range []string{"urn:cortexdb:class:products", "http://example.com/x", "urn:cortexdb:products"} {
		if _, _, ok := rowOf(bad); ok {
			t.Errorf("rowOf(%s) read a row", bad)
		}
	}
}

// The whole of an ERP connection against a real database: SF_TEST_ERP_DSN is a postgres
// connection string to a database holding the demo ERP (customers, products, sales_orders,
// shipments). Without it the test says so and stops.
func TestAnERPIsReadThroughAPlanAPersonSigned(t *testing.T) {
	dsn := os.Getenv("SF_TEST_ERP_DSN")
	if dsn == "" {
		t.Skip("SF_TEST_ERP_DSN unset: no database to read")
	}
	ctx := context.Background()
	addr := startAthanor(t, &fakePipeline{})
	schema := forging
	s, _ := newSync(t, addr, &schema, (&library{docs: map[string]DocRef{}}).lib())

	st, err := s.ConnectERP(ctx, "huaduan", "postgres", dsn, "public")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if st.Plan == nil || st.Plan.State != "draft" || len(st.Plan.Columns) == 0 {
		t.Fatalf("plan = %+v", st.Plan)
	}
	b, _ := json.Marshal(st)
	if pw := password(dsn); pw != "" && strings.Contains(string(b), pw) {
		t.Fatal("the status carries the database password")
	}
	if fi, err := os.Stat(s.erpPath("huaduan")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the connection file is %v (%v), want 0600", fi.Mode(), err)
	}
	if _, err := s.SignERP(ctx, "huaduan", "not-the-hash", "李工"); err != ErrStaleHash {
		t.Fatalf("a signature over another hash answered %v", err)
	}

	var changes []ERPChange
	for _, c := range st.Plan.Columns {
		switch {
		case c.Column == "name":
			changes = append(changes, ERPChange{Table: c.Table, Column: c.Column, Action: "keep", Reason: "公司和产品的名字"})
		case c.Action == "pseudonymize":
			changes = append(changes, ERPChange{Table: c.Table, Column: c.Column, Action: "drop", Reason: "用不到"})
		case c.Action == "redact" && c.Kind == "ip":
			changes = append(changes, ERPChange{Table: c.Table, Column: c.Column, Action: "keep", Reason: "认错了"})
		}
	}
	if st, err = s.AmendERP(ctx, "huaduan", changes, "李工"); err != nil {
		t.Fatalf("amend: %v", err)
	}
	if st, err = s.SignERP(ctx, "huaduan", st.Plan.Hash, "李工"); err != nil {
		t.Fatalf("sign: %v", err)
	}
	if st.Plan.State != "signed" || st.Signed != st.Plan.ID || st.Plan.SignedBy != "李工" || len(st.Runs) != 1 || st.Runs[0].Facts == 0 {
		t.Fatalf("after signing: %+v", st)
	}
	if _, err := s.AmendERP(ctx, "huaduan", changes, "李工"); err != ErrNotDraft {
		t.Fatalf("amending a signed plan answered %v", err)
	}

	r, err := s.Read(ctx, "huaduan", []string{"QZ-B20-4"})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var product, order *ERPRecord
	for i, rec := range r.ERP {
		switch {
		case rec.Table == "products" && rec.Key == "QZ-B20-4":
			product = &r.ERP[i]
		case rec.Table == "sales_orders" && rec.Fields["part_no"] == "QZ-B20-4":
			order = &r.ERP[i]
		}
	}
	if product == nil || product.Fields["material"] != "42CrMo" || product.Grade != "asserted" || product.Read == "" {
		t.Fatalf("product = %+v in %+v", product, r.ERP)
	}
	if order == nil || order.Links["references_products"] != "products QZ-B20-4" {
		t.Fatalf("order = %+v", order)
	}

	// a customer by name brings its orders, which point at it
	r, err = s.Read(ctx, "huaduan", []string{"远岳动力"})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	tables := []string{}
	for _, rec := range r.ERP {
		tables = append(tables, rec.Table)
	}
	if !slices.Contains(tables, "customers") || !slices.Contains(tables, "sales_orders") {
		t.Fatalf("远岳动力 brought %v", tables)
	}
	for _, rec := range r.ERP {
		if rec.Table == "customers" {
			if _, ok := rec.Fields["contact_name"]; ok {
				t.Fatalf("a dropped column reached the brain: %+v", rec)
			}
			if p := rec.Fields["contact_phone"]; p != "" && !strings.Contains(p, "*") {
				t.Fatalf("a phone number reached the brain unmasked: %q", p)
			}
		}
	}

	if other, err := s.Read(ctx, "huaduan2", []string{"QZ-B20-4"}); err != nil || len(other.ERP) != 0 {
		t.Fatalf("a company with no database read %+v (%v)", other.ERP, err)
	}
	if err := s.DisconnectERP("huaduan"); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Read(ctx, "huaduan", []string{"QZ-B20-4"}); len(r.ERP) != 0 {
		t.Fatalf("a disconnected database is still read: %+v", r.ERP)
	}
}

func password(dsn string) string {
	if at := strings.LastIndex(dsn, "@"); at > 0 {
		if colon := strings.LastIndex(dsn[:at], ":"); colon >= 0 {
			return dsn[colon+1 : at]
		}
	}
	return ""
}
