package athanor

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/liliang-cn/alchemy/pkg/alchemy"
	"github.com/liliang-cn/alchemy/pkg/wire"
	alchemyv1 "github.com/liliang-cn/alchemy/proto/alchemy/v1"
	athanorv1 "github.com/liliang-cn/athanor/proto/athanor/v1"

	"smartfactory/internal/knowledge"
)

// Sync keeps each company's library governed in Athanor: every document, at its latest version,
// extracted under the company's current vocabulary and loaded into the brain, and nothing that
// left the library. It is a reconciliation, so it needs nothing but the library and its own
// record of what it asked Athanor for: an Athanor that restarted and forgot its jobs is asked
// again, a document that changed while its job ran is extracted again.
//
// What it does not do is decide anything a person should: a job alchemy holds for review stays
// held (it is answered in Athanor's review page) and is loaded once it finishes.

// DocRef is a document in a company's library.
type DocRef struct {
	ID      string
	Title   string
	Version int
}

// Library is what Sync reads a company's documents from.
type Library struct {
	Docs func(company string) ([]DocRef, error)
	// Text is a document's text as markdown.
	Text func(company, id string) (string, error)
	// Original, when set, returns the uploaded original file (.docx/.pdf/.pptx/image) so alchemy
	// parses native document structure directly instead of flattened markdown.
	Original func(company, id string) (name string, data []byte, mediaType string, ok bool)
	// KnownEntities, when set, returns the company's authoritative registry entries (stations,
	// machines, lines, products) so alchemy grounds extracted entities against real IDs and names.
	KnownEntities func(company string) ([]alchemy.KnownEntity, error)
}

// Doc states, as Status reports them.
const (
	StateRunning = "running" // alchemy is reading it
	StateHeld    = "held"    // waiting for a person in Athanor's review page
	StateLoaded  = "loaded"  // in the brain
	StateFailed  = "failed"  // the job failed; tried again after retryAfter or on a new version
)

const (
	// inFlight bounds the documents being extracted at once: each is a stream of model calls.
	inFlight   = 2
	retryAfter = time.Hour
	tick       = 20 * time.Second
)

type docState struct {
	Title    string    `json:"title"`
	Version  int       `json:"version"`
	Ontology string    `json:"ontology"`
	Job      string    `json:"job,omitempty"`
	PrevJob  string    `json:"prev_job,omitempty"`
	State    string    `json:"state"`
	Load     string    `json:"load,omitempty"`
	Error    string    `json:"error,omitempty"`
	Updated  time.Time `json:"updated"`
	// Attempt counts the jobs this document was sent as: a retry is a new job, not the old
	// one's answer again (CreateJob is idempotent on its key).
	Attempt int `json:"attempt,omitempty"`
	// Entities and Relations are what the load wrote.
	Entities  int64 `json:"entities,omitempty"`
	Relations int64 `json:"relations,omitempty"`
}

type companyState struct {
	Ontology string               `json:"ontology"`
	Docs     map[string]*docState `json:"docs"`
}

type Sync struct {
	c      *Client
	schema func(company string) (knowledge.Schema, error)
	lib    Library
	dir    string
	log    *slog.Logger
	// started is when this process began: a document that failed before it is tried again at
	// once (the model or its key may be what was fixed), one that failed since waits retryAfter
	started time.Time

	// erpRunning is set while the due ERP runs are under way, so a slow database never holds up
	// the libraries and two passes never overlap
	erpRunning atomic.Bool

	mu     sync.Mutex
	dirty  map[string]bool
	active map[string]bool
	kick   chan struct{}
}

// NewSync keeps its record of each company in dir.
func NewSync(c *Client, schema func(string) (knowledge.Schema, error), lib Library, dir string, log *slog.Logger) (*Sync, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Sync{c: c, schema: schema, lib: lib, dir: dir, log: log,
		started: time.Now(), dirty: map[string]bool{}, active: map[string]bool{}, kick: make(chan struct{}, 1)}, nil
}

// Changed says a company's library or vocabulary may have changed.
func (s *Sync) Changed(company string) {
	s.mu.Lock()
	s.dirty[company] = true
	s.mu.Unlock()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Run reconciles until ctx ends: the companies said to have changed, and those with documents
// still on their way, every tick.
func (s *Sync) Run(ctx context.Context) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		case <-t.C:
			if s.erpRunning.CompareAndSwap(false, true) {
				go func() {
					defer s.erpRunning.Store(false)
					s.runDueERP(ctx)
				}()
			}
		}
		s.mu.Lock()
		todo := map[string]bool{}
		for c := range s.dirty {
			todo[c] = true
		}
		for c := range s.active {
			todo[c] = true
		}
		s.dirty = map[string]bool{}
		s.mu.Unlock()
		for company := range todo {
			more, err := s.Reconcile(ctx, company)
			if err != nil {
				s.log.Warn("athanor: reconcile", "company", company, "err", err)
				more = true
			}
			s.mu.Lock()
			if more {
				s.active[company] = true
			} else {
				delete(s.active, company)
			}
			s.mu.Unlock()
		}
	}
}

func (s *Sync) path(company string) string { return filepath.Join(s.dir, company+".json") }

func (s *Sync) load(company string) *companyState {
	st := &companyState{Docs: map[string]*docState{}}
	if b, err := os.ReadFile(s.path(company)); err == nil {
		json.Unmarshal(b, st)
	}
	if st.Docs == nil {
		st.Docs = map[string]*docState{}
	}
	return st
}

func (s *Sync) save(company string, st *companyState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path(company) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path(company))
}

// LoadName is the name a document's graph has in the brain.
func LoadName(company, doc string) string { return "smartfactory." + company + ".doc." + doc }

// Reconcile brings one company's documents in Athanor up to its library, a step at a time; more
// is whether anything is still on its way.
func (s *Sync) Reconcile(ctx context.Context, company string) (more bool, err error) {
	schema, err := s.schema(company)
	if err != nil {
		return false, err
	}
	onto, err := s.c.PublishVocabulary(ctx, company, schema)
	if err != nil {
		return true, err
	}
	vocab, err := Document(onto, schema)
	if err != nil {
		return false, err
	}
	docs, err := s.lib.Docs(company)
	if err != nil {
		return true, err
	}
	st := s.load(company)
	defer func() {
		if e := s.save(company, st); e != nil && err == nil {
			err = e
		}
	}()
	if st.Ontology != onto && st.Ontology != "" {
		s.log.Info("athanor: vocabulary changed, documents are read again", "company", company, "from", st.Ontology, "to", onto)
	}
	st.Ontology = onto

	// what left the library leaves the brain
	want := map[string]DocRef{}
	for _, d := range docs {
		want[d.ID] = d
	}
	for id, d := range st.Docs {
		if _, ok := want[id]; ok {
			continue
		}
		if d.Job != "" && (d.State == StateRunning || d.State == StateHeld) {
			s.c.pipeline.DeleteJob(s.c.auth(ctx), &alchemyv1.DeleteJobRequest{JobId: d.Job})
		}
		if d.Load != "" {
			_, err := s.c.gov.DropLoad(s.c.auth(ctx), &athanorv1.DropLoadRequest{Load: d.Load, By: s.c.cfg.By, Why: "removed from the company's library"})
			if err != nil && status.Code(err) != codes.NotFound {
				return true, fmt.Errorf("drop %s: %w", d.Load, err)
			}
		}
		delete(st.Docs, id)
	}

	// first what is on its way, then what should start
	ids := make([]string, 0, len(docs))
	for _, d := range docs {
		ids = append(ids, d.ID)
	}
	sort.Strings(ids)
	running := 0
	for _, id := range ids {
		d := st.Docs[id]
		if d == nil || d.State != StateRunning && d.State != StateHeld {
			continue
		}
		if err := s.poll(ctx, company, id, d); err != nil {
			return true, err
		}
		if d.State == StateRunning {
			running++
		}
	}
	for _, id := range ids {
		ref, d := want[id], st.Docs[id]
		current := d != nil && d.Version == ref.Version && d.Ontology == onto
		if current && (d.State == StateLoaded || d.State == StateRunning || d.State == StateHeld) {
			continue
		}
		if current && d.State == StateFailed && time.Since(d.Updated) < retryAfter && d.Updated.After(s.started) {
			continue
		}
		if d != nil && d.Job != "" && (d.State == StateRunning || d.State == StateHeld) {
			// a newer version, or a new vocabulary: the old job's graph is not wanted
			s.c.pipeline.DeleteJob(s.c.auth(ctx), &alchemyv1.DeleteJobRequest{JobId: d.Job})
		}
		if running >= inFlight {
			more = true
			continue
		}
		attempt := 1
		prevJob := ""
		if d != nil {
			attempt = d.Attempt + 1
			if d.State == StateLoaded && d.Job != "" {
				prevJob = d.Job
			} else if d.PrevJob != "" {
				prevJob = d.PrevJob
			}
		}
		next, err := s.submit(ctx, company, ref, onto, vocab, attempt, prevJob)
		if err != nil {
			return true, err
		}
		if d != nil {
			next.Load = d.Load
			next.PrevJob = prevJob
		}
		st.Docs[id] = next
		running++
	}
	for _, d := range st.Docs {
		if d.State == StateRunning || d.State == StateHeld {
			more = true
		}
	}
	return more, nil
}

func (s *Sync) submit(ctx context.Context, company string, ref DocRef, onto string, vocab []byte, attempt int, prevJob string) (*docState, error) {
	chunkName := ref.Title + ".md"
	mediaType := "text/markdown"
	var payload []byte
	if s.lib.Original != nil {
		if origName, origData, origMedia, ok := s.lib.Original(company, ref.ID); ok && len(origData) > 0 {
			chunkName = origName
			payload = origData
			mediaType = origMedia
		}
	}
	if len(payload) == 0 {
		text, err := s.lib.Text(company, ref.ID)
		if err != nil {
			return nil, err
		}
		payload = []byte(text)
	}
	up, err := s.c.pipeline.UploadSource(s.c.auth(ctx))
	if err != nil {
		return nil, fmt.Errorf("upload %s: %w", ref.ID, err)
	}
	if err := up.Send(&alchemyv1.SourceChunk{Name: chunkName, Kind: alchemyv1.SourceKind_SOURCE_KIND_DOCUMENT,
		MediaType: mediaType, Data: payload}); err != nil {
		return nil, fmt.Errorf("upload %s: %w", ref.ID, err)
	}
	src, err := up.CloseAndRecv()
	if err != nil {
		return nil, fmt.Errorf("upload %s: %w", ref.ID, err)
	}
	var knownPB []*alchemyv1.KnownEntity
	if s.lib.KnownEntities != nil {
		if known, kerr := s.lib.KnownEntities(company); kerr == nil && len(known) > 0 {
			knownPB = make([]*alchemyv1.KnownEntity, 0, len(known))
			for _, ke := range known {
				knownPB = append(knownPB, wire.KnownEntityToProto(ke))
			}
		}
	}
	req := &alchemyv1.CreateJobRequest{
		SourceIds: []string{src.GetId()}, Ontology: string(vocab), Part: "prose",
		Models: &alchemyv1.Models{Llm: s.c.cfg.LLM.proto(true), Embedder: s.c.cfg.Embedder.proto(false)},
		// the job's id in Athanor: one URL path segment, readable in its review page
		IdempotencyKey:      fmt.Sprintf("smartfactory.%s.doc.%s.v%d.%s.%d", company, ref.ID, ref.Version, onto, attempt),
		KnownEntities:       knownPB,
		BaseJobId:           prevJob,
		ReuseAcrossOntology: prevJob != "",
		OcrMixedMedia:       true,
	}
	job, err := s.c.pipeline.CreateJob(s.c.auth(ctx), req)
	if err != nil && prevJob != "" && (status.Code(err) == codes.NotFound || status.Code(err) == codes.FailedPrecondition) {
		// Base job may have expired or been evicted on Athanor restart; retry fresh without BaseJobId.
		req.BaseJobId = ""
		req.ReuseAcrossOntology = false
		job, err = s.c.pipeline.CreateJob(s.c.auth(ctx), req)
	}
	if err != nil {
		return nil, fmt.Errorf("job for %s: %w", ref.ID, err)
	}
	s.log.Info("athanor: document sent", "company", company, "doc", ref.ID, "version", ref.Version, "job", job.GetId(), "vocabulary", onto)
	return &docState{Title: ref.Title, Version: ref.Version, Ontology: onto, Job: job.GetId(), State: StateRunning, Attempt: attempt, Updated: time.Now()}, nil
}

// poll moves a document on by what its job did.
func (s *Sync) poll(ctx context.Context, company, id string, d *docState) error {
	j, err := s.c.pipeline.GetJob(s.c.auth(ctx), &alchemyv1.GetJobRequest{JobId: d.Job})
	if status.Code(err) == codes.NotFound {
		// Athanor forgot it (a restart, or it expired): read it again
		d.State, d.Error, d.Updated, d.Version = StateFailed, "Athanor no longer has the job", time.Now().Add(-retryAfter), -1
		return nil
	}
	if err != nil {
		return fmt.Errorf("job %s: %w", d.Job, err)
	}
	switch j.GetState() {
	case alchemyv1.JobState_JOB_STATE_SUCCEEDED:
		load := LoadName(company, id)
		out, err := s.c.gov.Load(s.c.auth(ctx), &athanorv1.LoadRequest{Job: d.Job, Load: load, Replace: true})
		if err != nil {
			return fmt.Errorf("load %s: %w", load, err)
		}
		d.State, d.Load, d.Error, d.Updated = StateLoaded, load, "", time.Now()
		d.Entities, d.Relations = out.GetReport().GetEntities(), out.GetReport().GetRelations()
		s.log.Info("athanor: document loaded", "company", company, "doc", id, "load", load,
			"entities", d.Entities, "relations", d.Relations, "violations", out.GetReport().GetViolations())
	case alchemyv1.JobState_JOB_STATE_NEEDS_REVIEW:
		if d.State != StateHeld {
			s.log.Info("athanor: document held for review", "company", company, "doc", id, "job", d.Job)
			d.State, d.Updated = StateHeld, time.Now()
		}
	case alchemyv1.JobState_JOB_STATE_FAILED, alchemyv1.JobState_JOB_STATE_EXPIRED, alchemyv1.JobState_JOB_STATE_CANCELLED:
		d.State, d.Error, d.Updated = StateFailed, cmpOr(j.GetError(), j.GetState().String()), time.Now()
		s.log.Warn("athanor: document failed", "company", company, "doc", id, "job", d.Job, "err", d.Error)
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// DocStatus is where one document stands.
type DocStatus struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Version   int       `json:"version"`
	State     string    `json:"state"`
	Job       string    `json:"job,omitempty"`
	PrevJob   string    `json:"prev_job,omitempty"`
	Load      string    `json:"load,omitempty"`
	Error     string    `json:"error,omitempty"`
	Entities  int64     `json:"entities,omitempty"`
	Relations int64     `json:"relations,omitempty"`
	Updated   time.Time `json:"updated"`
}

// Status is where each of the company's documents stands, and the vocabulary they are read under.
func (s *Sync) Status(company string) (vocabulary string, docs []DocStatus) {
	st := s.load(company)
	for id, d := range st.Docs {
		docs = append(docs, DocStatus{ID: id, Title: d.Title, Version: d.Version, State: d.State, Job: d.Job, PrevJob: d.PrevJob, Load: d.Load,
			Error: d.Error, Entities: d.Entities, Relations: d.Relations, Updated: d.Updated})
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].ID < docs[j].ID })
	return st.Ontology, docs
}
