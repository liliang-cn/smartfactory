package stores

import (
	"errors"
	"strings"
	"testing"
)

type fakeTwin struct{ ids []string }

func (t *fakeTwin) CompanyIDs() []string { return t.ids }

func open(t *testing.T) (*Service, *fakeTwin) {
	tw := &fakeTwin{ids: []string{"acme"}}
	s, err := Open(t.TempDir(), tw, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.Categories = func(string) []Category {
		return []Category{{Key: "bar", Label: "棒料", Kind: Part, Unit: "t", Fields: []string{"牌号", "规格"}}, {Key: "part", Label: "标准件", Kind: Part, Unit: "件"}}
	}
	return s, tw
}

func problems(err error) string {
	var p *Problems
	if errors.As(err, &p) {
		return p.Error()
	}
	return ""
}

func TestPartsLedgerAndSafetyStock(t *testing.T) {
	s, _ := open(t)
	var events []string
	s.Event = func(_, kind, _, text string) { events = append(events, kind+" "+text) }
	bolt, err := s.SaveItem("acme", Item{Cat: "part", Code: "M24", Name: "高强度螺栓", Safety: 20})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Record("acme", "王", MoveInput{Item: bolt.ID, Kind: In, Qty: 30}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Record("acme", "李", MoveInput{Item: bolt.ID, Kind: Out, Qty: 40}); !strings.Contains(problems(err), "只剩 30") {
		t.Fatalf("issued more than in store: %v", err)
	}
	_, after, err := s.Record("acme", "李", MoveInput{Item: bolt.ID, Kind: Out, Qty: 12, Ref: "HP-101 维修"})
	if err != nil || after.Stock != 18 || !after.Low {
		t.Fatalf("after issue: %+v %v", after, err)
	}
	if len(events) != 1 || !strings.Contains(events[0], "安全库存") {
		t.Fatalf("low stock not noted once: %v", events)
	}
	m, after, err := s.Record("acme", "王", MoveInput{Item: bolt.ID, Kind: Count, Qty: 16})
	if err != nil || m.Delta != -2 || after.Stock != 16 {
		t.Fatalf("count: %+v %+v %v", m, after, err)
	}
	if _, err := s.SaveItem("acme", Item{Cat: "part", Code: "M24", Name: "另一个"}); !strings.Contains(problems(err), "已经有了") {
		t.Fatalf("duplicate code: %v", err)
	}
}

// A receipt keeps the lot it came in, who made it and its certificate; moves can be found by lot.
func TestLots(t *testing.T) {
	s, _ := open(t)
	bar, err := s.SaveItem("acme", Item{Cat: "bar", Code: "GB-42CrMo-80", Name: "42CrMo 圆钢 φ80", Unit: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Record("acme", "王", MoveInput{Item: bar.ID, Kind: In, Qty: 10, Lot: "26A10231", Supplier: "华东特钢", Cert: "ZB-001"}); err != nil {
		t.Fatal(err)
	}
	s.Record("acme", "王", MoveInput{Item: bar.ID, Kind: In, Qty: 5, Lot: "26B1", Supplier: "北方重钢"})
	ms, err := s.Moves("acme", "", "26A10231", 0)
	if err != nil || len(ms) != 1 || ms[0].Supplier != "华东特钢" || ms[0].Cert != "ZB-001" {
		t.Fatalf("by lot: %+v %v", ms, err)
	}
	if it, _ := s.Item("acme", bar.ID); it.Stock != 15 {
		t.Errorf("stock: %v", it.Stock)
	}
}

// A demo company with a seed file starts with it, once; a company of its own starts empty; what
// is exported imports into another company as it was.
func TestSeedAndBundle(t *testing.T) {
	s, _ := open(t)
	if err := s.Seed("acme"); err != nil {
		t.Fatal(err)
	}
	if its, _ := s.Items("acme", ""); len(its) != 0 {
		t.Fatalf("a company of its own got a demo's stores: %d items", len(its))
	}
	ents, _ := seeds.ReadDir("seed")
	if len(ents) == 0 {
		t.Fatal("no seed files")
	}
	for _, e := range ents {
		c := strings.TrimSuffix(e.Name(), ".json")
		if err := s.Seed(c); err != nil {
			t.Fatalf("%s: %v", c, err)
		}
		its, _ := s.Items(c, "")
		boms, _ := s.BOMs(c, "")
		if len(its) < 5 || len(boms) == 0 {
			t.Errorf("%s: %d items, %d BOMs", c, len(its), len(boms))
		}
		if err := s.Seed(c); err != nil {
			t.Fatal(err)
		}
		if again, _ := s.Items(c, ""); len(again) != len(its) {
			t.Errorf("%s seeded twice", c)
		}
	}
	b, err := s.Export("huaduan")
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Purchases) == 0 {
		t.Error("huaduan's purchases were not seeded")
	}
	if err := s.Import("copy", "管理员", *b); err != nil {
		t.Fatal(err)
	}
	a, _ := s.Items("huaduan", "")
	c, _ := s.Items("copy", "")
	if len(a) != len(c) {
		t.Fatalf("copy: %d items, want %d", len(c), len(a))
	}
	for i := range a {
		if a[i].Code != c[i].Code || a[i].Stock != c[i].Stock {
			t.Errorf("%s: %v, want %s %v", c[i].Code, c[i].Stock, a[i].Code, a[i].Stock)
		}
	}
	x, _ := s.BOMs("copy", "")
	y, _ := s.BOMs("huaduan", "")
	if len(x) != len(y) {
		t.Errorf("BOMs: %d, want %d", len(x), len(y))
	}
}
