package athanor

import (
	"context"
	"sort"
	"strconv"
	"strings"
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
	Quote       string  `json:"quote,omitempty"`
	ValidFrom   string  `json:"valid_from,omitempty"`
	ValidTo     string  `json:"valid_to,omitempty"`
}

// maxFacts bounds one name's answer: the assistant asks again with a narrower name.
const maxFacts = 40

const factsQuery = `MATCH (a)-[r]->(b)
WHERE (a.name CONTAINS $name OR b.name CONTAINS $name)
  AND r._run STARTS WITH $run AND r._grade <> $refused AND r._grade <> $held
RETURN a.name, a._declared_type, type(r), b.name, b._declared_type,
  r._source, r._chunk, r._grade, r._reviewed_by, r._model, r._ontology, r._confidence,
  r._quote, r._valid_from, r._valid_to
LIMIT 40`

// Facts is what the brain holds about each name (a substring of either end of a relation) from
// the company's own documents, the checked facts before the unchecked ones.
func (c *Client) Facts(ctx context.Context, company string, names []string) ([]Fact, error) {
	run := LoadName(company, "") // smartfactory.<company>.doc.
	seen := map[string]bool{}
	var out []Fact
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		rows, err := c.cypher(ctx, factsQuery, map[string]any{"name": name, "run": run, "refused": "refused", "held": "held"})
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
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
		Model: s(9), Vocabulary: s(10), Confidence: conf, Quote: s(12), ValidFrom: s(13), ValidTo: s(14)}
}

// Reading is what an assistant is given: the facts, the documents whose facts are not in them
// yet because a person has still to answer what they were held for, and the rows of the
// company's own database (its ERP) that mention the names.
type Reading struct {
	Facts []Fact      `json:"facts"`
	Held  []string    `json:"held,omitempty"`
	ERP   []ERPRecord `json:"erp,omitempty"`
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
	if conn, err := s.erpLoad(company); err == nil && conn != nil && conn.Signed != "" {
		if r.ERP, err = s.c.Records(ctx, conn.Signed, names); err != nil {
			return Reading{}, err
		}
	}
	return r, nil
}
