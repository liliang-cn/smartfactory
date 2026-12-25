package athanor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/liliang-cn/alchemy/pkg/ontology"
	athanorv1 "github.com/liliang-cn/athanor/proto/athanor/v1"

	"smartfactory/internal/knowledge"
)

// A company's vocabulary is published in Athanor as the lineage smartfactory-<company>, one
// version per change: alchemy stamps the version on every record it checks, so a fact in the
// brain says which edit of the company's classes it was read under. SmartFactory is where the
// vocabulary comes from (the industry packs and the company's own); Athanor keeps its versions.

// Lineage is the company's vocabulary lineage in Athanor.
func Lineage(company string) string { return "smartfactory-" + company }

type vocabEntity struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Supers      []string `json:"supers,omitempty"`
}

type vocabRelation struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	From        []string `json:"from,omitempty"`
	To          []string `json:"to,omitempty"`
}

type vocabPart struct {
	Entities  []vocabEntity   `json:"entities"`
	Relations []vocabRelation `json:"relations"`
}

type vocabDoc struct {
	ID    string               `json:"id"`
	Parts map[string]vocabPart `json:"parts"`
}

// prose is the company's schema as alchemy's prose vocabulary: every class an entity type carrying
// its native supers inheritance, and every relation pointing directly at its declared domain and
// range (alchemy v0.11+ resolves subtype inheritance natively via EntityType.Supers).
func prose(s knowledge.Schema) vocabPart {
	declared := map[string]bool{}
	for _, c := range s.Classes {
		if strings.TrimSpace(c.Name) != "" {
			declared[c.Name] = true
		}
	}
	var p vocabPart
	for _, c := range s.Classes {
		var supers []string
		for _, sup := range c.Supers {
			if sup != c.Name && declared[sup] && !slices.Contains(supers, sup) {
				supers = append(supers, sup)
			}
		}
		p.Entities = append(p.Entities, vocabEntity{Name: c.Name, Description: c.Note, Supers: supers})
	}
	for _, r := range s.Relations {
		v := vocabRelation{Name: r.Name, Description: r.Note}
		if r.Domain != "" {
			if !declared[r.Domain] {
				continue // a domain no class declares: alchemy would refuse the document
			}
			v.From = []string{r.Domain}
		}
		if r.Range != "" {
			if !declared[r.Range] {
				continue // a range no class declares: alchemy would refuse the document
			}
			v.To = []string{r.Range}
		}
		p.Relations = append(p.Relations, v)
	}
	return p
}

// Document is the vocabulary document of a schema under an id, checked the way Athanor and alchemy
// will read it.
func Document(id string, s knowledge.Schema) ([]byte, error) {
	b, err := json.Marshal(vocabDoc{ID: id, Parts: map[string]vocabPart{"prose": prose(s)}})
	if err != nil {
		return nil, err
	}
	if _, err := ontology.Load(bytes.NewReader(b)); err != nil {
		return nil, err
	}
	return b, nil
}

// ExtractionSchema exports the company's ontology prose vocabulary as a JSON Schema
// using alchemy v0.8.0's ontology.Vocabulary.ExtractionSchema (or strict enum mode).
func ExtractionSchema(id string, s knowledge.Schema, strict bool) (map[string]any, error) {
	if strings.TrimSpace(id) == "" {
		id = "smartfactory@1"
	}
	doc, err := Document(id, s)
	if err != nil {
		return nil, err
	}
	onto, err := ontology.Load(bytes.NewReader(doc))
	if err != nil {
		return nil, err
	}
	vocab, err := onto.Vocabulary(ontology.Part("prose"))
	if err != nil {
		return nil, err
	}
	if strict {
		return vocab.ExtractionSchemaStrict(), nil
	}
	return vocab.ExtractionSchema(), nil
}

// partsOf is a document without its id, as the same bytes whoever wrote it: two versions with the
// same parts say the same thing.
func partsOf(doc []byte) (string, error) {
	var d struct {
		Parts map[string]vocabPart `json:"parts"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		return "", err
	}
	b, err := json.Marshal(d.Parts)
	return string(b), err
}

// PublishVocabulary makes the schema the company's published vocabulary and returns its id: the
// current one when it already says this, otherwise a new version drafted and published.
func (c *Client) PublishVocabulary(ctx context.Context, company string, s knowledge.Schema) (string, error) {
	lineage := Lineage(company)
	want, err := Document(lineage+"@0", s)
	if err != nil {
		return "", fmt.Errorf("vocabulary: %w", err)
	}
	wantParts, _ := partsOf(want)
	cur, err := c.gov.CurrentOntology(c.auth(ctx), &athanorv1.CurrentOntologyRequest{Lineage: lineage})
	switch {
	case err == nil:
		if have, _ := partsOf(cur.GetDocument()); have == wantParts {
			return cur.GetId(), nil
		}
	case status.Code(err) != codes.NotFound:
		return "", fmt.Errorf("current vocabulary: %w", err)
	}
	list, err := c.gov.ListOntologies(c.auth(ctx), &athanorv1.ListOntologiesRequest{Lineage: lineage})
	if err != nil {
		return "", fmt.Errorf("vocabulary versions: %w", err)
	}
	next := 1
	for _, v := range list.GetVersions() {
		if n, err := strconv.Atoi(strings.TrimPrefix(v.GetId(), lineage+"@")); err == nil && n >= next {
			next = n + 1
		}
	}
	id := fmt.Sprintf("%s@%d", lineage, next)
	doc, err := Document(id, s)
	if err != nil {
		return "", fmt.Errorf("vocabulary: %w", err)
	}
	if _, err := c.gov.DraftOntology(c.auth(ctx), &athanorv1.DraftOntologyRequest{Document: doc, Note: "the company's classes and relations as SmartFactory has them"}); err != nil {
		return "", fmt.Errorf("draft %s: %w", id, err)
	}
	if _, err := c.gov.PublishOntology(c.auth(ctx), &athanorv1.PublishOntologyRequest{Id: id, By: c.cfg.By}); err != nil {
		return "", fmt.Errorf("publish %s: %w", id, err)
	}
	return id, nil
}
