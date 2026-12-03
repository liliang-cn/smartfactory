package agents

import (
	"context"
	"fmt"

	"smartfactory/internal/objects"
)

const recordsPrompt = `
公司自己定义的记录（类型和字段由管理员在后台定义，比如设备附件、项目、批次、供应商）：
- 先用 record_types 看有哪些类型、每个类型有哪些字段；再用 records_query 按文字或某个字段的值找记录。出处写【记录：类型名】。
`

// recordTools read what the company keeps records of, as its administrators defined it.
func recordTools(svc *objects.Service, company string) []tool {
	return []tool{
		{name: "record_types", desc: "这家公司自己定义的记录类型：每个类型的编号、名称、字段（编号、名称、类型、选项、单位）和记录数。",
			params: obj(map[string]any{}),
			run: func(context.Context, args) (any, error) {
				ts, err := svc.Types(company)
				if err != nil {
					return nil, err
				}
				if len(ts) == 0 {
					return map[string]any{"types": []any{}, "note": "这家公司还没有定义记录类型"}, nil
				}
				return map[string]any{"types": ts}, nil
			}},
		{name: "records_query", desc: "查一个类型的记录：query 按任意字段的文字找（如设备编号、编号、名字），field 和 value 按某个字段等于某个值找（如 place=在机）；都不填列最近改过的。一次最多 30 条，total 是一共有几条。",
			params: obj(map[string]any{
				"type":  prop("string", "类型编号（record_types 里的 id）"),
				"query": prop("string", "要找的文字（可省）"),
				"field": prop("string", "字段编号（可省）"),
				"value": prop("string", "这个字段的值（和 field 一起用）"),
			}, "type"),
			run: func(_ context.Context, a args) (any, error) {
				t, err := svc.Type(company, a.str("type"))
				if err != nil {
					return nil, fmt.Errorf("没有类型 %s，先用 record_types 看有哪些", a.str("type"))
				}
				p, err := svc.Records(company, t.ID, objects.Query{Q: a.str("query"), Field: a.str("field"), Value: a.str("value"), Limit: 30})
				if err != nil {
					return nil, err
				}
				out := make([]map[string]any, 0, len(p.Records))
				for _, r := range p.Records {
					out = append(out, map[string]any{"id": r.ID, "title": r.Title, "data": r.Data, "updated": r.Updated.In(shanghai).Format("2006-01-02 15:04")})
				}
				return map[string]any{"type": t.Name, "fields": t.Fields, "records": out, "total": p.Total}, nil
			}},
	}
}
