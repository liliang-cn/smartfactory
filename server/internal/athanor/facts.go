package athanor

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	cortexv1 "github.com/liliang-cn/cortexdb/v2/pkg/rpc/v1"
)

// Reading the brain back. Every fact a load wrote carries where it came from (the document, the
// passage, the model and the vocabulary it was read under) and a grade: verified and
// self_consistent were checked, asserted is a reading nobody has checked yet, held is waiting for
// a person and refused broke the vocabulary. Only the first three are facts; the rest stay in the
// brain for the review page, not for an answer.
//
// The read goes over cortexdb.v1 on the same connection as everything else. A company sees only
// what its own documents' loads wrote: every load is named smartfactory.<company>.doc.<id>, and
// the run a fact carries is that name.

// Fact is one relation in the brain with its provenance.
type Fact struct {
	Subject     string  `json:"subject"`
	SubjectType string  `json:"subject_type,omitempty"`
	Relation    string  `json:"relation"`
	Object      string  `json:"object"`
	ObjectType  string  `json:"object_type,omitempty"`
	Document    string  `json:"document"`
	Passage     int     `json:"passage"` // 1 is the document's first passage
	Grade       string  `json:"grade"`
	ReviewedBy  string  `json:"reviewed_by,omitempty"`
	Model       string  `json:"model,omitempty"`
	Vocabulary  string  `json:"vocabulary,omitempty"`
	Confidence  float64 `json:"confidence,omitempty"`
}

// maxFacts bounds one name's answer: the assistant asks again with a narrower name.
const maxFacts = 40

const factsQuery = `MATCH (a)-[r]->(b)
WHERE (a.name CONTAINS $name OR b.name CONTAINS $name)
  AND r._run STARTS WITH $run AND r._grade <> $refused AND r._grade <> $held
RETURN a.name, a._declared_type, type(r), b.name, b._declared_type,
  r._source, r._chunk, r._grade, r._reviewed_by, r._model, r._ontology, r._confidence
LIMIT 40`

// Facts is what the brain holds about each name (a substring of either end of a relation) from
// the company's own documents, the checked facts before the unchecked ones.
func (c *Client) Facts(ctx context.Context, company string, names []string) ([]Fact, error) {
	tools := cortexv1.NewToolsServiceClient(c.conn)
	run := LoadName(company, "") // smartfactory.<company>.doc.
	seen := map[string]bool{}
	var out []Fact
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		args, _ := json.Marshal(map[string]any{"query": factsQuery, "params": map[string]any{
			"name": name, "run": run, "refused": "refused", "held": "held"}})
		res, err := tools.CallTool(c.auth(ctx), &cortexv1.CallToolRequest{Name: "graph_cypher_query", ArgsJson: string(args)})
		if err != nil {
			return nil, fmt.Errorf("athanor brain: %w", err)
		}
		var r struct {
			Rows  [][]any `json:"rows"`
			Error string  `json:"error"`
		}
		if err := json.Unmarshal([]byte(res.GetResultJson()), &r); err != nil {
			return nil, fmt.Errorf("athanor brain: %w", err)
		}
		if r.Error != "" {
			return nil, fmt.Errorf("athanor brain: %s", r.Error)
		}
		for _, row := range r.Rows {
			f := factOf(row)
			key := f.Subject + "\x00" + f.Relation + "\x00" + f.Object + "\x00" + f.Document + "\x00" + strconv.Itoa(f.Passage)
			if f.Subject == "" || f.Object == "" || seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, f)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return gradeRank[out[i].Grade] < gradeRank[out[j].Grade] })
	if len(out) > maxFacts {
		out = out[:maxFacts]
	}
	return out, nil
}

var gradeRank = map[string]int{"verified": 0, "self_consistent": 1, "asserted": 2}

func factOf(row []any) Fact {
	s := func(i int) string {
		if i < len(row) {
			if v, ok := row[i].(string); ok {
				return v
			}
		}
		return ""
	}
	passage, _ := strconv.Atoi(s(6))
	passage++ // the brain counts passages from 0, a citation from 1
	conf, _ := strconv.ParseFloat(s(11), 64)
	return Fact{Subject: s(0), SubjectType: s(1), Relation: s(2), Object: s(3), ObjectType: s(4),
		Document: strings.TrimSuffix(s(5), ".md"), Passage: passage, Grade: s(7), ReviewedBy: s(8),
		Model: s(9), Vocabulary: s(10), Confidence: conf}
}

// Reading is what an assistant is given: the facts, and the documents whose facts are not in
// them yet because a person has still to answer what they were held for.
type Reading struct {
	Facts []Fact   `json:"facts"`
	Held  []string `json:"held,omitempty"`
}

// Read is the facts about names from the company's documents, with the documents still held.
func (s *Sync) Read(ctx context.Context, company string, names []string) (Reading, error) {
	facts, err := s.c.Facts(ctx, company, names)
	if err != nil {
		return Reading{}, err
	}
	r := Reading{Facts: facts}
	if r.Facts == nil {
		r.Facts = []Fact{}
	}
	_, docs := s.Status(company)
	for _, d := range docs {
		if d.State == StateHeld {
			r.Held = append(r.Held, d.Title)
		}
	}
	return r, nil
}
