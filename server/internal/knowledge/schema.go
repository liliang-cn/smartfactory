package knowledge

import (
	"slices"
	"sort"
)

// Schema is a company's vocabulary as a whole: the built-in classes and relations of the
// process graph with its industry packs' and its own on top. It is what something outside reads
// to know what kinds of things the company talks about and how they relate, without the rules,
// the named things or the constraints.
type Schema struct {
	Classes   []SchemaClass    `json:"classes"`
	Relations []SchemaRelation `json:"relations"`
}

type SchemaClass struct {
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
	// Supers are every class it is a kind of, its parents' parents included.
	Supers []string `json:"supers,omitempty"`
}

type SchemaRelation struct {
	Name   string `json:"name"`
	Domain string `json:"domain,omitempty"`
	Range  string `json:"range,omitempty"`
	Note   string `json:"note,omitempty"`
}

// Schema is the company's vocabulary.
func (b *Base) Schema(company string) (Schema, error) {
	m, err := b.model(company)
	if err != nil {
		return Schema{}, err
	}
	return schemaOf(m.Ontology), nil
}

func schemaOf(o *Ontology) Schema {
	if o == nil {
		o = &Ontology{}
	}
	notes := map[string]string{}
	var order []string
	seen := map[string]bool{}
	add := func(name string) {
		if name != "" && !seen[name] {
			seen[name] = true
			order = append(order, name)
		}
	}
	for _, c := range builtinClasses {
		add(c.Name)
	}
	for _, c := range o.Classes {
		add(c.Name)
		if c.Note != "" {
			notes[c.Name] = c.Note
		}
		for _, s := range c.Sub {
			add(s)
		}
	}
	supers := superclasses(o)
	var s Schema
	for _, name := range order {
		var sup []string
		for p := range supers([]string{name}) {
			if p != name {
				sup = append(sup, p)
			}
		}
		sort.Strings(sup)
		s.Classes = append(s.Classes, SchemaClass{Name: name, Note: notes[name], Supers: sup})
	}

	for _, r := range builtinRelations {
		if !o.declares(r.Name) {
			s.Relations = append(s.Relations, SchemaRelation{Name: r.Name, Domain: r.Domain, Range: r.Range})
		}
	}
	for _, r := range o.Relations {
		s.Relations = append(s.Relations, SchemaRelation{Name: r.Name, Domain: r.Domain, Range: r.Range, Note: r.Note})
		if r.Inverse != "" && r.Inverse != r.Name && !slices.ContainsFunc(o.Relations, func(x OntRelation) bool { return x.Name == r.Inverse }) {
			s.Relations = append(s.Relations, SchemaRelation{Name: r.Inverse, Domain: r.Range, Range: r.Domain, Note: r.Note})
		}
	}
	return s
}
