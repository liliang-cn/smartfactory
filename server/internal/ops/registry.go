package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"smartfactory/internal/auth"
	"smartfactory/internal/mcptools"
)

// Op is one thing the console can do, declared once: the admin pages call it through its REST
// route, MCP clients and agents through its name. Its input is a struct whose JSON schema is
// derived from its fields (and their jsonschema tags).
type Op struct {
	Name string `json:"name"`
	// Group is what it works on (objects, industries …), for listing.
	Group string `json:"group"`
	Desc  string `json:"desc"`
	// Write: it changes something (an agent proposes it, a person confirms).
	Write  bool               `json:"write"`
	Schema *jsonschema.Schema `json:"schema"`
	run    func(ctx context.Context, who auth.Who, via string, raw json.RawMessage) (any, error)
}

// Call runs the op with its input as JSON.
func (op Op) Call(ctx context.Context, who auth.Who, via string, raw json.RawMessage) (any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	return op.run(ctx, who, via, raw)
}

func defOp[In any](group, name, desc string, write bool, fn func(ctx context.Context, who auth.Who, via string, in In) (any, error)) Op {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("op %s: %v", name, err))
	}
	return Op{Name: name, Group: group, Desc: desc, Write: write, Schema: schema,
		run: func(ctx context.Context, who auth.Who, via string, raw json.RawMessage) (any, error) {
			var in In
			dec := json.NewDecoder(strings.NewReader(string(raw)))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&in); err != nil {
				return nil, fail(400, "参数不对：%v", err)
			}
			return fn(ctx, who, via, in)
		}}
}

// Ops are every op, in the order they are listed.
func (o *Ops) Ops() []Op {
	return o.objectOps()
}

// Op is the op of a name.
func (o *Ops) Op(name string) (Op, bool) {
	for _, op := range o.Ops() {
		if op.Name == name {
			return op, true
		}
	}
	return Op{}, false
}

// OpTools adapts every declared op into an MCP tool, keeping permission and audit checks in one place.
func (o *Ops) OpTools() []mcptools.OpTool {
	ops := o.Ops()
	out := make([]mcptools.OpTool, len(ops))
	for i, op := range ops {
		op := op
		out[i] = mcptools.OpTool{
			Name:        op.Name,
			Description: op.Desc,
			Schema:      op.Schema,
			Call: func(ctx context.Context, who auth.Who, raw json.RawMessage) (any, error) {
				return op.Call(ctx, who, "mcp", raw)
			},
		}
	}
	return out
}
