package agents

import (
	"context"
	"errors"
)

// governedTool reads the governed brain: relations extracted from the company's documents under
// its vocabulary, checked against it, and kept with the document and passage each came from.
func governedTool(read func(ctx context.Context, company string, names []string) (any, error), company string) tool {
	return tool{name: "governed_facts",
		desc: "查资料库里经过本体校验的事实：从公司文档按本体抽取出来、没有违反本体、也不在等审核的关系（谁生产什么、用到什么物料、卖给哪个客户、哪条产线有哪些设备），每条都带来自哪份文档的第几段、校验等级（verified 已核对、self_consistent 文档内自洽、asserted 模型读出未核对）。" +
			"给 names（设备编号、产品、物料、客户、产线名、订单号）。held 里是正在等人审核的文档，它们的内容还没有进来。" +
			"接了 ERP 数据库时，erp 里是数据库里提到这些名字的行和指向它们的行（客户的订单、订单的发货）：table 是表，key 是主键，fields 是各列的值（打了 * 的是按计划脱敏过的），links 是外键指向的行，read 是读库的时间，grade 是 asserted（ERP 里这样记，没人核对过）。",
		params: obj(map[string]any{
			"names": strList("要查的名字，如 IH-101、42CrMo、远岳动力、SO-26-1101"),
		}),
		run: func(ctx context.Context, a args) (any, error) {
			names := a.list("names")
			if len(names) == 0 {
				return nil, errors.New("给 names：要查的设备、产品、物料、客户或产线名")
			}
			if len(names) > 8 {
				names = names[:8]
			}
			return read(ctx, company, names)
		},
	}
}
