package athanor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/liliang-cn/alchemy/pkg/alchemy"
	"github.com/liliang-cn/alchemy/pkg/ontology"
	"github.com/liliang-cn/alchemy/pkg/service"
	"github.com/liliang-cn/athanor/pkg/server"
	athanorv1 "github.com/liliang-cn/athanor/proto/athanor/v1"

	"smartfactory/internal/knowledge"
)

// A real Athanor in the test process, its pipeline replaced by one that "reads" every document
// as a station and the machine it is: the whole conversation over gRPC is the real one.

type fakePipeline struct {
	mu      sync.Mutex
	runs    int
	vocab   []string // the vocabulary id each job was read under
	baseIDs []string // base_job_id passed on each run
	known   [][]alchemy.KnownEntity
	hold    bool
}

func (f *fakePipeline) Run(_ context.Context, jobID string, spec service.JobSpec, _ chan<- service.Event, _ service.Inbox) (alchemy.Result, error) {
	var doc struct {
		ID string `json:"id"`
	}
	json.Unmarshal([]byte(spec.Ontology), &doc)
	f.mu.Lock()
	f.runs++
	f.vocab = append(f.vocab, doc.ID)
	baseID := ""
	if spec.Base != nil {
		baseID = spec.Base.Job
	}
	f.baseIDs = append(f.baseIDs, baseID)
	f.known = append(f.known, append([]alchemy.KnownEntity(nil), spec.KnownEntities...))
	hold := f.hold
	f.mu.Unlock()
	prov := alchemy.Provenance{Source: "doc.md", Producer: alchemy.ProducerLLMExtract, Ontology: doc.ID, Model: "fake", Quote: "HP-101 是热模锻压力机"}
	r := alchemy.Result{
		Job: jobID,
		Entities: []alchemy.Entity{
			{ID: "st", Type: "工位", Name: "HP-101", Provenance: prov},
			{ID: "m", Type: "设备", Name: "热模锻压力机", Provenance: prov},
		},
		Relations: []alchemy.Relation{{From: "st", To: "m", Type: "设备是", ValidFrom: "2026-01-01", Provenance: prov}},
	}
	if hold {
		r.Conflicts = []alchemy.Conflict{{Kind: alchemy.ConflictCardinality, Subject: "st", Detail: "two documents disagree"}}
	}
	return r, nil
}

func startAthanor(t *testing.T, run service.Runner) (addr string) {
	t.Helper()
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys.json")
	os.WriteFile(keys, []byte(`{"keys":[{"id":"smartfactory","secret":"sf-secret","clearance":"read-write"}]}`), 0o600)
	ctx, cancel := context.WithCancel(context.Background())
	srv, err := server.New(ctx, server.Options{DBPath: filepath.Join(dir, "brain.db"), GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0",
		KeyFile: keys, Spool: dir, Runner: run})
	if err != nil {
		t.Fatalf("athanor: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		srv.Close()
	})
	g, _ := srv.Addrs()
	return g
}

var forging = knowledge.Schema{
	Classes: []knowledge.SchemaClass{
		{Name: "工位"}, {Name: "设备"}, {Name: "压力机", Supers: []string{"设备"}}, {Name: "产品"},
	},
	Relations: []knowledge.SchemaRelation{
		{Name: "设备是", Domain: "工位", Range: "设备"},
		{Name: "生产", Domain: "产线", Range: "产品"}, // no class 产线: left out
	},
}

type library struct {
	mu   sync.Mutex
	docs map[string]DocRef
}

func (l *library) set(d DocRef) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.docs[d.ID] = d
}

func (l *library) remove(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.docs, id)
}

func (l *library) lib() Library {
	return Library{
		Docs: func(string) ([]DocRef, error) {
			l.mu.Lock()
			defer l.mu.Unlock()
			var out []DocRef
			for _, d := range l.docs {
				out = append(out, d)
			}
			return out, nil
		},
		Text: func(_, id string) (string, error) { return "# " + id + "\n\nHP-101 是热模锻压力机。\n", nil },
	}
}

func newSync(t *testing.T, addr string, schema *knowledge.Schema, lib Library) (*Sync, *Client) {
	t.Helper()
	c, err := Dial(Config{Addr: addr, Key: "sf-secret", LLM: Model{Name: "fake", Endpoint: "http://127.0.0.1:1/v1"}, By: "smartfactory"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	s, err := NewSync(c, func(string) (knowledge.Schema, error) { return *schema, nil }, lib, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return s, c
}

// settle reconciles until nothing is on its way.
func settle(t *testing.T, s *Sync, company string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		more, err := s.Reconcile(context.Background(), company)
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if !more {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_, docs := s.Status(company)
	t.Fatalf("never settled: %+v", docs)
}

func TestTheVocabularyIsTheSchemaWithNativeSubclasses(t *testing.T) {
	doc, err := Document("smartfactory-huaduan@1", forging)
	if err != nil {
		t.Fatalf("Document: %v", err)
	}
	var d vocabDoc
	json.Unmarshal(doc, &d)
	p := d.Parts["prose"]
	if len(p.Entities) != 4 {
		t.Fatalf("entities = %+v", p.Entities)
	}
	var press vocabEntity
	for _, e := range p.Entities {
		if e.Name == "压力机" {
			press = e
		}
	}
	if strings.Join(press.Supers, ",") != "设备" {
		t.Fatalf("压力机 supers = %+v, want [设备]", press.Supers)
	}
	if len(p.Relations) != 1 || p.Relations[0].Name != "设备是" || strings.Join(p.Relations[0].To, ",") != "设备" {
		t.Fatalf("relations = %+v; want 设备是 -> 设备 (native supers), and 生产 (no class 产线) left out", p.Relations)
	}
	onto, err := ontology.Load(bytes.NewReader(doc))
	if err != nil {
		t.Fatalf("ontology.Load: %v", err)
	}
	v, err := onto.Vocabulary(ontology.PartProse)
	if err != nil {
		t.Fatalf("Vocabulary: %v", err)
	}
	if ok, reason := v.AllowsRelation("设备是", "工位", "压力机"); !ok {
		t.Fatalf("expected subclass 压力机 to be allowed as target of 设备是: %s", reason)
	}
}

func TestTheLibraryIsGovernedAndFollowsItsChanges(t *testing.T) {
	pipe := &fakePipeline{}
	addr := startAthanor(t, pipe)
	lib := &library{docs: map[string]DocRef{}}
	lib.set(DocRef{ID: "d1", Title: "作业指导书", Version: 1})
	lib.set(DocRef{ID: "d2", Title: "点检规程", Version: 1})
	lib.set(DocRef{ID: "d3", Title: "检验标准", Version: 1})
	schema := forging
	s, c := newSync(t, addr, &schema, lib.lib())

	settle(t, s, "huaduan")
	onto, docs := s.Status("huaduan")
	if onto != "smartfactory-huaduan@1" || len(docs) != 3 {
		t.Fatalf("status = %s %+v", onto, docs)
	}
	for _, d := range docs {
		if d.State != StateLoaded || d.Load != LoadName("huaduan", d.ID) || d.Entities != 2 {
			t.Fatalf("doc %+v, want loaded with its graph", d)
		}
	}
	loads, err := c.gov.ListLoads(c.auth(context.Background()), &athanorv1.ListLoadsRequest{})
	if err != nil || len(loads.GetLoads()) != 3 {
		t.Fatalf("brain holds %+v (%v), want 3 loads", loads.GetLoads(), err)
	}

	// nothing changed: nothing is read again, and the vocabulary is not republished
	settle(t, s, "huaduan")
	if pipe.runs != 3 {
		t.Fatalf("runs = %d after a reconcile with nothing changed, want 3", pipe.runs)
	}

	// a new version is read again and replaces its load; a removed document leaves the brain
	lib.set(DocRef{ID: "d1", Title: "作业指导书", Version: 2})
	lib.remove("d3")
	settle(t, s, "huaduan")
	if pipe.runs != 4 {
		t.Fatalf("runs = %d, want the new version read once more", pipe.runs)
	}
	loads, _ = c.gov.ListLoads(c.auth(context.Background()), &athanorv1.ListLoadsRequest{})
	if len(loads.GetLoads()) != 2 {
		t.Fatalf("brain holds %d loads after a document left the library, want 2", len(loads.GetLoads()))
	}

	// a new vocabulary: a new version is published and every document is read under it
	schema.Classes = append(schema.Classes, knowledge.SchemaClass{Name: "缺陷"})
	settle(t, s, "huaduan")
	onto, _ = s.Status("huaduan")
	if onto != "smartfactory-huaduan@2" || pipe.runs != 6 || pipe.vocab[len(pipe.vocab)-1] != "smartfactory-huaduan@2" {
		t.Fatalf("vocabulary %s, runs %d (%v); want @2 and both documents read under it", onto, pipe.runs, pipe.vocab)
	}
}

func TestAHeldDocumentWaitsForAPerson(t *testing.T) {
	pipe := &fakePipeline{hold: true}
	addr := startAthanor(t, pipe)
	lib := &library{docs: map[string]DocRef{"d1": {ID: "d1", Title: "作业指导书", Version: 1}}}
	schema := forging
	s, c := newSync(t, addr, &schema, lib.lib())

	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := s.Reconcile(context.Background(), "huaduan"); err != nil {
			t.Fatal(err)
		}
		if _, docs := s.Status("huaduan"); len(docs) == 1 && docs[0].State == StateHeld {
			break
		}
		if time.Now().After(deadline) {
			_, docs := s.Status("huaduan")
			t.Fatalf("never held: %+v", docs)
		}
		time.Sleep(50 * time.Millisecond)
	}
	loads, _ := c.gov.ListLoads(c.auth(context.Background()), &athanorv1.ListLoadsRequest{})
	if len(loads.GetLoads()) != 0 {
		t.Fatalf("a held document reached the brain: %+v", loads.GetLoads())
	}
	more, _ := s.Reconcile(context.Background(), "huaduan")
	if !more || pipe.runs != 1 {
		t.Fatalf("a held document is still on its way and is not read again: more=%v runs=%d", more, pipe.runs)
	}
}

// The assistant reads back what the documents' loads wrote, with where each fact came from, and
// never another company's.
func TestFactsComeBackWithTheirDocumentAndOnlyForTheirCompany(t *testing.T) {
	addr := startAthanor(t, &fakePipeline{})
	lib := &library{docs: map[string]DocRef{"d1": {ID: "d1", Title: "作业指导书", Version: 1}}}
	schema := forging
	s, _ := newSync(t, addr, &schema, lib.lib())
	settle(t, s, "huaduan")

	r, err := s.Read(context.Background(), "huaduan", []string{"HP-101"})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(r.Facts) != 1 {
		t.Fatalf("facts = %+v, want the one relation the document gave", r.Facts)
	}
	f := r.Facts[0]
	if f.Subject != "HP-101" || f.Relation != "设备是" || f.Object != "热模锻压力机" || f.Document != "doc" || f.Passage != 1 || f.Vocabulary != "smartfactory-huaduan@1" || f.Grade == "" {
		t.Fatalf("fact = %+v", f)
	}
	if f.Quote != "HP-101 是热模锻压力机" || f.ValidFrom != "2026-01-01" {
		t.Fatalf("expected quote & valid_from to survive Athanor round-trip, got %+v", f)
	}
	other, err := s.Read(context.Background(), "huaduan2", []string{"HP-101"})
	if err != nil || len(other.Facts) != 0 {
		t.Fatalf("another company read %+v (%v)", other.Facts, err)
	}
}

func TestKnownEntitiesBaseJobDiffAndBrainHealth(t *testing.T) {
	pipe := &fakePipeline{}
	addr := startAthanor(t, pipe)
	lib := &library{docs: map[string]DocRef{"d1": {ID: "d1", Title: "工艺卡", Version: 1}}}
	l := lib.lib()
	l.KnownEntities = func(company string) ([]alchemy.KnownEntity, error) {
		return []alchemy.KnownEntity{
			{ID: "station:HP-101", Type: "工位", Name: "HP-101", Aliases: []string{"1号压机"}},
		}, nil
	}
	schema := forging
	s, c := newSync(t, addr, &schema, l)

	settle(t, s, "huaduan")
	if len(pipe.known) != 1 || len(pipe.known[0]) != 1 || pipe.known[0][0].Name != "HP-101" {
		t.Fatalf("expected known_entities forwarded to alchemy job, got %+v", pipe.known)
	}

	// Bump document version: second job should receive first job as BaseJobId and DiffDoc should use server DiffJobs RPC
	lib.set(DocRef{ID: "d1", Title: "工艺卡", Version: 2})
	settle(t, s, "huaduan")
	if len(pipe.baseIDs) != 2 || pipe.baseIDs[1] == "" {
		t.Fatalf("expected BaseJobId forwarded on re-extraction, got %+v", pipe.baseIDs)
	}
	diff, err := s.DiffDoc(context.Background(), "huaduan", "d1")
	if err != nil {
		t.Fatalf("DiffDoc: %v", err)
	}
	if diff.BaseJob == "" || diff.HeadJob == "" || diff.BaseJob == diff.HeadJob {
		t.Fatalf("unexpected diff job IDs: %+v", diff)
	}

	health, err := c.BrainHealth(context.Background())
	if err != nil {
		t.Fatalf("BrainHealth: %v", err)
	}
	if health.GetLoadedGraphs() != 1 {
		t.Fatalf("BrainHealth loaded_graphs = %d, want 1", health.GetLoadedGraphs())
	}
}
