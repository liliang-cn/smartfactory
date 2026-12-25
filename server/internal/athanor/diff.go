package athanor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/liliang-cn/alchemy/pkg/alchemy"
	alchemydiff "github.com/liliang-cn/alchemy/pkg/diff"
	"github.com/liliang-cn/alchemy/pkg/recall"
	"github.com/liliang-cn/alchemy/pkg/wire"
	alchemyv1 "github.com/liliang-cn/alchemy/proto/alchemy/v1"
)

// ErrNoPrevJob is returned when a document has no earlier completed job to diff against.
var ErrNoPrevJob = errors.New("这份文档还没有上一版的治理结果可以对比")

// DiffFieldChange records one changed field on an entity across two alchemy jobs.
type DiffFieldChange = alchemydiff.FieldChange

// DiffEntityChange records all changed fields on one entity between base and head jobs.
type DiffEntityChange = alchemydiff.EntityChange

// DiffSummary counts entity and relation changes between two alchemy extraction jobs.
type DiffSummary = alchemydiff.Summary

// JobDiff is the cross-job entity/relation delta between two alchemy extraction jobs.
type JobDiff = alchemydiff.Result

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

// DiffJobs computes the cross-job entity and relation delta between baseJob and headJob,
// using alchemy v0.11's server-side DiffJobs RPC when available and falling back to streaming.
func (c *Client) DiffJobs(ctx context.Context, baseJob, headJob string) (*JobDiff, error) {
	resp, err := c.pipeline.DiffJobs(c.auth(ctx), &alchemyv1.DiffJobsRequest{
		BaseJobId: baseJob,
		HeadJobId: headJob,
	})
	if err == nil {
		return wire.DiffFromProto(resp), nil
	}
	if status.Code(err) != codes.Unimplemented {
		return nil, fmt.Errorf("diff jobs %s..%s: %w", baseJob, headJob, err)
	}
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

// DiffResults compares two alchemy.Result snapshots using alchemy's public pkg/diff package.
func DiffResults(baseJob, headJob string, baseRes, headRes alchemy.Result) *JobDiff {
	return alchemydiff.Compare(baseJob, headJob, baseRes, headRes)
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
