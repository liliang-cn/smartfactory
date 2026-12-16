package athanor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"

	"github.com/liliang-cn/alchemy/pkg/alchemy"
	"github.com/liliang-cn/alchemy/pkg/recall"
	"github.com/liliang-cn/alchemy/pkg/wire"
	alchemyv1 "github.com/liliang-cn/alchemy/proto/alchemy/v1"
)

// ErrNoPrevJob is returned when a document has no earlier completed job to diff against.
var ErrNoPrevJob = errors.New("这份文档还没有上一版的治理结果可以对比")

// DiffFieldChange records one changed field on an entity across two alchemy jobs.
type DiffFieldChange struct {
	Field  string `json:"field"`
	Before any    `json:"before,omitempty"`
	After  any    `json:"after,omitempty"`
}

// DiffEntityChange records all changed fields on one entity between base and head jobs.
type DiffEntityChange struct {
	ID      string            `json:"id"`
	Type    string            `json:"type"`
	Name    string            `json:"name"`
	Changes []DiffFieldChange `json:"changes"`
}

// DiffSummary counts entity and relation changes between two alchemy extraction jobs.
type DiffSummary struct {
	AddedEntities    int `json:"added_entities"`
	RemovedEntities  int `json:"removed_entities"`
	ChangedEntities  int `json:"changed_entities"`
	AddedRelations   int `json:"added_relations"`
	RemovedRelations int `json:"removed_relations"`
}

// JobDiff is the cross-job entity/relation delta between two alchemy extraction jobs (v0.10.0).
type JobDiff struct {
	BaseJob          string             `json:"base_job"`
	HeadJob          string             `json:"head_job"`
	Summary          DiffSummary        `json:"summary"`
	AddedEntities    []alchemy.Entity   `json:"added_entities"`
	RemovedEntities  []alchemy.Entity   `json:"removed_entities"`
	ChangedEntities  []DiffEntityChange `json:"changed_entities"`
	AddedRelations   []alchemy.Relation `json:"added_relations"`
	RemovedRelations []alchemy.Relation `json:"removed_relations"`
}

// StreamJobResult streams and reassembles an alchemy job's full extraction result via wire.Pages.
func (c *Client) StreamJobResult(ctx context.Context, jobID string) (alchemy.Result, error) {
	st, err := c.pipeline.StreamResult(c.auth(ctx), &alchemyv1.GetResultRequest{JobId: jobID})
	if err != nil {
		return alchemy.Result{}, fmt.Errorf("stream job %s: %w", jobID, err)
	}
	var pages []*alchemyv1.ResultPage
	for {
		p, err := st.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return alchemy.Result{}, fmt.Errorf("recv job %s: %w", jobID, err)
		}
		pages = append(pages, p)
	}
	return wire.Pages(pages)
}

// DiffJobs computes the cross-job entity and relation delta between baseJob and headJob.
func (c *Client) DiffJobs(ctx context.Context, baseJob, headJob string) (*JobDiff, error) {
	baseRes, err := c.StreamJobResult(ctx, baseJob)
	if err != nil {
		return nil, err
	}
	headRes, err := c.StreamJobResult(ctx, headJob)
	if err != nil {
		return nil, err
	}
	return DiffResults(baseJob, headJob, baseRes, headRes), nil
}

// DiffDoc compares the current governed extraction of docID against its previous loaded job.
func (s *Sync) DiffDoc(ctx context.Context, company, docID string) (*JobDiff, error) {
	st := s.load(company)
	d := st.Docs[docID]
	if d == nil || d.Job == "" || d.PrevJob == "" {
		return nil, ErrNoPrevJob
	}
	return s.c.DiffJobs(ctx, d.PrevJob, d.Job)
}

// DiffResults compares two alchemy.Result snapshots by entity ID/type/name/attributes and relations.
func DiffResults(baseJob, headJob string, baseRes, headRes alchemy.Result) *JobDiff {
	baseEnts := map[string]alchemy.Entity{}
	for _, e := range baseRes.Entities {
		baseEnts[e.ID] = e
	}
	headEnts := map[string]alchemy.Entity{}
	for _, e := range headRes.Entities {
		headEnts[e.ID] = e
	}

	diff := &JobDiff{
		BaseJob:          baseJob,
		HeadJob:          headJob,
		AddedEntities:    []alchemy.Entity{},
		RemovedEntities:  []alchemy.Entity{},
		ChangedEntities:  []DiffEntityChange{},
		AddedRelations:   []alchemy.Relation{},
		RemovedRelations: []alchemy.Relation{},
	}

	for id, he := range headEnts {
		be, ok := baseEnts[id]
		if !ok {
			diff.AddedEntities = append(diff.AddedEntities, he)
			continue
		}
		var changes []DiffFieldChange
		if be.Type != he.Type {
			changes = append(changes, DiffFieldChange{Field: "type", Before: be.Type, After: he.Type})
		}
		if be.Name != he.Name {
			changes = append(changes, DiffFieldChange{Field: "name", Before: be.Name, After: he.Name})
		}
		if !reflect.DeepEqual(be.Aliases, he.Aliases) {
			changes = append(changes, DiffFieldChange{Field: "aliases", Before: be.Aliases, After: he.Aliases})
		}
		if !reflect.DeepEqual(be.Attributes, he.Attributes) {
			changes = append(changes, DiffFieldChange{Field: "attributes", Before: be.Attributes, After: he.Attributes})
		}
		if len(changes) > 0 {
			diff.ChangedEntities = append(diff.ChangedEntities, DiffEntityChange{
				ID: id, Type: he.Type, Name: he.Name, Changes: changes,
			})
		}
	}
	for id, be := range baseEnts {
		if _, ok := headEnts[id]; !ok {
			diff.RemovedEntities = append(diff.RemovedEntities, be)
		}
	}

	relKey := func(r alchemy.Relation) string {
		return r.Type + "\x00" + r.From + "\x00" + r.To
	}
	baseRels := map[string]alchemy.Relation{}
	for _, r := range baseRes.Relations {
		baseRels[relKey(r)] = r
	}
	headRels := map[string]alchemy.Relation{}
	for _, r := range headRes.Relations {
		headRels[relKey(r)] = r
	}
	for k, hr := range headRels {
		if _, ok := baseRels[k]; !ok {
			diff.AddedRelations = append(diff.AddedRelations, hr)
		}
	}
	for k, br := range baseRels {
		if _, ok := headRels[k]; !ok {
			diff.RemovedRelations = append(diff.RemovedRelations, br)
		}
	}

	sort.Slice(diff.AddedEntities, func(i, j int) bool { return diff.AddedEntities[i].ID < diff.AddedEntities[j].ID })
	sort.Slice(diff.RemovedEntities, func(i, j int) bool { return diff.RemovedEntities[i].ID < diff.RemovedEntities[j].ID })
	sort.Slice(diff.ChangedEntities, func(i, j int) bool { return diff.ChangedEntities[i].ID < diff.ChangedEntities[j].ID })
	sort.Slice(diff.AddedRelations, func(i, j int) bool { return relKey(diff.AddedRelations[i]) < relKey(diff.AddedRelations[j]) })
	sort.Slice(diff.RemovedRelations, func(i, j int) bool { return relKey(diff.RemovedRelations[i]) < relKey(diff.RemovedRelations[j]) })

	diff.Summary = DiffSummary{
		AddedEntities:    len(diff.AddedEntities),
		RemovedEntities:  len(diff.RemovedEntities),
		ChangedEntities:  len(diff.ChangedEntities),
		AddedRelations:   len(diff.AddedRelations),
		RemovedRelations: len(diff.RemovedRelations),
	}
	return diff
}

// JobRecall is a deterministic, citation-verified answer pack built with alchemy v0.10.0
// pkg/recall.FromResult over one extraction job.
type JobRecall struct {
	Load      string              `json:"load"`
	Types     []recall.TypeCount  `json:"types"`
	Matches   []recall.Node       `json:"matches"`
	Claims    []recall.Claim      `json:"claims"`
	Citations []recall.Citation   `json:"citations"`
}

// RecallFromResult runs deterministic entity/claim/citation lookup over res using
// alchemy v0.10.0's zero-DB recall.FromResult reader.
func RecallFromResult(ctx context.Context, load string, res alchemy.Result, names []string) (*JobRecall, error) {
	reader := recall.FromResult(load, res)
	types, err := reader.Types(ctx, load)
	if err != nil {
		return nil, err
	}
	out := &JobRecall{
		Load:      load,
		Types:     types,
		Matches:   []recall.Node{},
		Claims:    []recall.Claim{},
		Citations: []recall.Citation{},
	}
	seenNode := map[string]bool{}
	seenCite := map[string]bool{}
	for _, raw := range names {
		q := strings.TrimSpace(raw)
		if q == "" {
			continue
		}
		found, err := reader.Find(ctx, load, q, 20)
		if err != nil {
			return nil, err
		}
		for _, n := range found.Nodes {
			if seenNode[n.ID] {
				continue
			}
			seenNode[n.ID] = true
			out.Matches = append(out.Matches, n)
			claims, err := reader.Claims(ctx, load, n.ID)
			if err != nil {
				return nil, err
			}
			for _, cl := range claims {
				out.Claims = append(out.Claims, cl)
				if cl.Source != "" && cl.Chunk >= 0 {
					mark := recall.Mark(cl.Source, cl.Chunk)
					if !seenCite[mark] {
						if cite, cerr := reader.Cite(ctx, load, cl.Source, cl.Chunk); cerr == nil {
							seenCite[mark] = true
							out.Citations = append(out.Citations, cite)
						}
					}
				}
			}
		}
	}
	return out, nil
}

// RecallJob streams jobID's result and runs deterministic citation-verified recall over it.
func (c *Client) RecallJob(ctx context.Context, jobID string, names []string) (*JobRecall, error) {
	res, err := c.StreamJobResult(ctx, jobID)
	if err != nil {
		return nil, err
	}
	return RecallFromResult(ctx, jobID, res, names)
}
