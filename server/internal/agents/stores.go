package agents

import (
	"context"
	"fmt"
	"strings"

	"smartfactory/internal/stores"
)

// storeKinds are the assistants that get the store tools, and which.
var storeKinds = map[string][]string{
	"docs":    {"stock_query", "bom_query", "where_used", "material_shortage"},
	"notes":   {"stock_query", "bom_query", "where_used", "material_shortage"},
	"service": {"stock_query", "bom_query", "material_shortage"},
}

// storeToolsOf are the store tools an assistant of a kind works with (none without stores).
func storeToolsOf(have bool, kind string) []string {
	if !have {
		return nil
	}
	return storeKinds[kind]
}

// storePrompt is how an assistant of a kind uses them.
func storePrompt(have bool, kind string) string {
	if !have || storeKinds[kind] == nil {
		return ""
	}
	return `
库房：
- 问库存（某种材料、规格还有多少，某个标准件够不够，哪些低于安全库存），用 stock_query；出处写【库房】。
- 问某个零件用到哪些物料（标准件、原材料、外购件、辅料）、BOM 是哪个版本、做多少件要多少料，用 bom_query；问某样物料用在哪些零件上，用 where_used；出处写【BOM】。
- 问缺什么料、某样料（如 40Cr 棒料）缺多少、工单齐不齐套，用 material_shortage，它按在做和排队的工单展开 BOM、按排产顺序分库存；出处写【齐套】。
`
}

// storeTools read the stores: what is in stock.
func storeTools(svc *stores.Service, company string) []tool {
	match := func(q string, fields ...string) bool {
		q = strings.ToLower(strings.Join(strings.Fields(q), ""))
		if q == "" {
			return true
		}
		text := strings.ToLower(strings.ReplaceAll(strings.Join(fields, " "), " ", ""))
		return strings.Contains(text, q)
	}
	return []tool{
		{name: "stock_query", desc: "查库房：按物料名称、编码、牌号、规格（如 42CrMo、φ80、M24 螺栓）找物料，给出现在的库存、单位、安全库存、是否低于安全库存、库位。query 为空时列出全部低于安全库存的物料。",
			params: obj(map[string]any{"query": prop("string", "物料名称、编码、牌号或规格（可省）")}),
			run: func(_ context.Context, a args) (any, error) {
				items, err := svc.Items(company, "")
				if err != nil {
					return nil, err
				}
				q := a.str("query")
				var out []map[string]any
				for _, it := range items {
					attrs := ""
					for k, v := range it.Attrs {
						attrs += k + v + " "
					}
					if q == "" && !it.Low || q != "" && !match(q, it.Code, it.Name, attrs) && !match(q, it.Name+attrs) {
						continue
					}
					m := map[string]any{"code": it.Code, "name": it.Name, "attrs": it.Attrs, "stock": it.Stock, "unit": it.Unit, "safety": it.Safety, "low": it.Low, "place": it.Place}
					out = append(out, m)
				}
				if len(items) == 0 {
					return map[string]any{"items": []any{}, "note": "库房里还没有建物料"}, nil
				}
				if out == nil {
					if q == "" {
						return map[string]any{"items": []any{}, "note": "没有低于安全库存的物料"}, nil
					}
					return nil, fmt.Errorf("库房里没有和“%s”对得上的物料", q)
				}
				return map[string]any{"items": out}, nil
			}},
	}
}
