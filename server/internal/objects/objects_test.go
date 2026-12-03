package objects

import (
	"errors"
	"strings"
	"testing"
)

// A company defines a kind of thing with its fields, keeps records of it that are checked against
// them, points one kind at another, finds records, and cannot delete what something still uses.
func TestTypesAndRecords(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err := s.SaveType("c", Type{ID: "Die", Name: "", Fields: nil}); err == nil {
		t.Fatal("a bad type was saved")
	} else if p := err.(*Problems); len(p.List) != 3 {
		t.Errorf("problems: %v", p.List)
	}
	if _, err := s.SaveType("c", Type{ID: "project", Name: "研发项目", Fields: []Field{{Key: "name", Label: "名称", Kind: Text, Required: true}}}); err != nil {
		t.Fatal(err)
	}
	die := Type{ID: "die", Name: "模具", Title: "no", Fields: []Field{
		{Key: "no", Label: "编号", Kind: Text, Required: true},
		{Key: "life", Label: "设计寿命", Kind: Integer, Unit: "次"},
		{Key: "place", Label: "位置", Kind: Select, Options: []string{"在机", "在库", " 在库 ", "返修中"}},
		{Key: "project", Label: "研发项目", Kind: Ref, To: "project"},
		{Key: "due", Label: "到期", Kind: Date},
	}}
	got, err := s.SaveType("c", die)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Fields[2].Options) != 3 {
		t.Errorf("options: %v", got.Fields[2].Options)
	}
	if _, err := s.SaveType("c", Type{ID: "x", Name: "x", Fields: []Field{{Key: "p", Kind: Ref, To: "nope"}}}); err == nil {
		t.Error("a ref to no type was saved")
	}

	pr, err := s.Create("c", "project", "陈工", Record{Data: map[string]any{"name": "新能源车转向节"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("c", "die", "孙磊", Record{Data: map[string]any{"no": "M-1", "life": "1.5", "place": "在外面", "project": "nope", "color": "red"}}); err == nil {
		t.Fatal("a bad record was saved")
	} else if p := err.(*Problems); len(p.List) != 4 {
		t.Errorf("problems: %v", p.List)
	}
	d, err := s.Create("c", "die", "孙磊", Record{ID: "M-1", Data: map[string]any{"no": "M-HP101-1", "life": "60000", "place": "在机", "project": pr.ID, "due": "2026-12-01"}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Data["life"] != 60000.0 || d.Title != "M-HP101-1" {
		t.Errorf("record: %+v", d)
	}
	if _, err := s.Create("c", "die", "孙磊", Record{ID: "M-1", Data: map[string]any{"no": "again"}}); err == nil {
		t.Error("an id was taken twice")
	}
	u, err := s.Update("c", "die", "M-1", "孙磊", map[string]any{"place": "返修中", "due": nil})
	if err != nil {
		t.Fatal(err)
	}
	if u.Data["place"] != "返修中" || u.Data["due"] != nil || u.Data["life"] != 60000.0 || !u.Created.Equal(d.Created) {
		t.Errorf("updated: %+v", u)
	}
	if _, err := s.Update("c", "die", "M-1", "孙磊", map[string]any{"no": ""}); err == nil {
		t.Error("a required field was cleared")
	}
	s.Create("c", "die", "", Record{Data: map[string]any{"no": "M-HP102-1", "place": "在库"}})

	page, err := s.Records("c", "die", Query{Q: "hp102"})
	if err != nil || page.Total != 1 || page.Records[0].Data["no"] != "M-HP102-1" {
		t.Errorf("search: %+v %v", page, err)
	}
	page, _ = s.Records("c", "die", Query{Field: "place", Value: "返修中"})
	if page.Total != 1 || page.Records[0].ID != "M-1" {
		t.Errorf("by field: %+v", page)
	}

	types, _ := s.Types("c")
	if len(types) != 2 || types[0].Name != "模具" || types[0].Records != 2 {
		t.Errorf("types: %+v", types)
	}

	if err := s.Delete("c", "project", pr.ID); !errors.Is(err, ErrInUse) || !strings.Contains(err.Error(), "模具") {
		t.Errorf("deleting a record pointed at: %v", err)
	}
	if err := s.DeleteType("c", "project", true); !errors.Is(err, ErrInUse) {
		t.Errorf("deleting a type pointed at: %v", err)
	}
	if err := s.DeleteType("c", "die", false); !errors.Is(err, ErrInUse) {
		t.Errorf("deleting a type with records: %v", err)
	}

	// export, then into another company
	b, err := s.Export("c")
	if err != nil || len(b.Records["die"]) != 2 {
		t.Fatalf("export: %+v %v", b, err)
	}
	if err := s.Seed("d", b); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Records("d", "die", Query{}); p.Total != 2 {
		t.Errorf("seeded: %+v", p)
	}
	s.DeleteType("d", "die", true)
	if err := s.Seed("d", b); err != nil {
		t.Fatal(err)
	}
	if ts, _ := s.Types("d"); len(ts) != 1 {
		t.Errorf("seeded twice: %+v", ts)
	}

	if err := s.DeleteType("c", "die", true); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("c", "project", pr.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record("c", "die", "M-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted with its type: %v", err)
	}
}

// Every seed file imports into an empty company.
func TestSeeds(t *testing.T) {
	ents, _ := seeds.ReadDir("seed")
	if len(ents) == 0 {
		t.Fatal("no seeds")
	}
	for _, e := range ents {
		s, _ := Open(t.TempDir())
		company := strings.TrimSuffix(e.Name(), ".json")
		b := SeedOf(company)
		if b == nil {
			t.Fatalf("%s does not read", e.Name())
		}
		if err := s.Seed(company, b); err != nil {
			t.Errorf("%s: %v", e.Name(), err)
		}
		s.Close()
	}
}
