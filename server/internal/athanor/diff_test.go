package athanor

import (
	"context"
	"testing"

	"github.com/liliang-cn/alchemy/pkg/alchemy"

	"smartfactory/internal/knowledge"
)

func TestModelProtoSetsResponseFormat(t *testing.T) {
	m := Model{Name: "gpt-4o", Endpoint: "https://example.test/v1", APIKey: "k"}
	llm := m.proto(true)
	if llm.GetOptions()["response_format"] != "auto" {
		t.Fatalf("default llm response_format = %q, want auto", llm.GetOptions()["response_format"])
	}
	if llm.GetOptions()["temperature"] != "0" {
		t.Fatalf("llm temperature = %q, want 0", llm.GetOptions()["temperature"])
	}
	emb := m.proto(false)
	if _, has := emb.GetOptions()["response_format"]; has {
		t.Fatalf("embedder should not set response_format: %+v", emb.GetOptions())
	}

	m.ResponseFormat = "json_schema"
	if got := m.proto(true).GetOptions()["response_format"]; got != "json_schema" {
		t.Fatalf("custom response_format = %q, want json_schema", got)
	}
}

func TestExtractionSchemaExport(t *testing.T) {
	s := knowledge.Schema{
		Classes: []knowledge.SchemaClass{
			{Name: "设备", Note: "车间生产设备"},
			{Name: "产品", Note: "在制或成品零件"},
		},
		Relations: []knowledge.SchemaRelation{
			{Name: "加工", Domain: "设备", Range: "产品", Note: "设备加工产品"},
		},
	}
	loose, err := ExtractionSchema("smartfactory-huaduan@1", s, false)
	if err != nil {
		t.Fatalf("ExtractionSchema loose: %v", err)
	}
	if loose["type"] != "object" {
		t.Fatalf("unexpected schema root: %+v", loose)
	}
	strict, err := ExtractionSchema("smartfactory-huaduan@1", s, true)
	if err != nil {
		t.Fatalf("ExtractionSchema strict: %v", err)
	}
	props := strict["properties"].(map[string]any)
	ents := props["entities"].(map[string]any)
	items := ents["items"].(map[string]any)
	entType := items["properties"].(map[string]any)["type"].(map[string]any)
	enum, ok := entType["enum"].([]string)
	if !ok || len(enum) != 2 {
		t.Fatalf("expected strict enum with 2 entity types, got %#v", entType["enum"])
	}
}

func TestDiffResultsAndRecallFromResult(t *testing.T) {
	base := alchemy.Result{
		Entities: []alchemy.Entity{
			{ID: "e1", Type: "设备", Name: "IH-101", Attributes: map[string]any{"power_kw": 800}},
			{ID: "e2", Type: "产品", Name: "曲轴毛坯"},
		},
		Relations: []alchemy.Relation{
			{Type: "加工", From: "e1", To: "e2", Provenance: alchemy.Provenance{Source: "工艺卡.docx", Chunk: 0}},
		},
		Chunks: []alchemy.Chunk{
			{Source: "工艺卡.docx", Index: 0, Text: "IH-101 中频加热炉加热曲轴毛坯，功率 800 kW。"},
		},
	}
	head := alchemy.Result{
		Entities: []alchemy.Entity{
			{ID: "e1", Type: "设备", Name: "IH-101", Attributes: map[string]any{"power_kw": 850}},
			{ID: "e2", Type: "产品", Name: "曲轴毛坯"},
			{ID: "e3", Type: "客户", Name: "远岳动力"},
		},
		Relations: []alchemy.Relation{
			{Type: "加工", From: "e1", To: "e2", Provenance: alchemy.Provenance{Source: "工艺卡.docx", Chunk: 0}},
			{Type: "交付", From: "e2", To: "e3", Provenance: alchemy.Provenance{Source: "工艺卡.docx", Chunk: 1}},
		},
		Chunks: []alchemy.Chunk{
			{Source: "工艺卡.docx", Index: 0, Text: "IH-101 中频加热炉加热曲轴毛坯，功率提升至 850 kW。"},
			{Source: "工艺卡.docx", Index: 1, Text: "曲轴毛坯交付远岳动力。"},
		},
	}

	diff := DiffResults("job-v1", "job-v2", base, head)
	if diff.Summary.AddedEntities != 1 || diff.Summary.ChangedEntities != 1 || diff.Summary.RemovedEntities != 0 {
		t.Fatalf("unexpected entity diff summary: %+v", diff.Summary)
	}
	if diff.Summary.AddedRelations != 1 || diff.Summary.RemovedRelations != 0 {
		t.Fatalf("unexpected relation diff summary: %+v", diff.Summary)
	}

	rec, err := RecallFromResult(context.Background(), "job-v2", head, []string{"IH-101"})
	if err != nil {
		t.Fatalf("RecallFromResult: %v", err)
	}
	if len(rec.Matches) != 1 || len(rec.Claims) != 1 || len(rec.Citations) != 1 {
		t.Fatalf("unexpected recall result: matches=%d claims=%d citations=%d", len(rec.Matches), len(rec.Claims), len(rec.Citations))
	}
	if rec.Citations[0].Source != "工艺卡.docx" || rec.Citations[0].Index != 0 {
		t.Fatalf("unexpected citation: %+v", rec.Citations[0])
	}
}
