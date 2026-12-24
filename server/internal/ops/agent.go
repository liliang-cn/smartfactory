package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	agentpkg "github.com/liliang-cn/agent-go/v3/pkg/agent"

	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"

	"smartfactory/internal/agents"
	"smartfactory/internal/auth"
	"smartfactory/internal/checks"
	"smartfactory/internal/erp"
	"smartfactory/internal/knowledge"
	"smartfactory/internal/mcptools"
	"smartfactory/internal/objects"
)

// The console agent: an administrator asks in words — what a customer is made of, who holds
// which token, what changed yesterday, what the knowledge base says about a machine — and it
// answers with the console's own operations. It changes nothing itself: a change comes back as
// an Action for the person to confirm, and runs as them.

const consolePrompt = `你是 SmartFactory 工作台的助手，帮这家公司的管理员搭建和管理自己的智能工厂（数字孪生）。

你能做的事都通过工具：
- 看：list_customers、get_customer（配置和知识库概况）、list_industries、get_industry、list_tokens、activity（操作记录）。
- 知识库：knowledge_search（文档和工艺）、knowledge_entity（工艺图里一样东西的上下游和关系）、knowledge_health（知识图谱健康诊断：覆盖度、新鲜度、召回延迟、告警）、knowledge_paths（按流评分追踪多跳影响链路）、experience_recall（检索历史运维/排障/调参经验）。
- 本体：ontology（行业包声明的类、关系、规则、约束和约束现在的状况）、ontology_instances（一个类有哪些东西，可按关系的值筛）、ontology_explain（一样东西的类和事实，推理出的带为什么）。回答推理出的结论时把「为什么」一起说。
- 生产工单：list_orders（ERP 下达的工单：排队、生产中、完成、撤回）、erp_status（ERP 怎么接的、上次拉取和回调怎么样）。
- 生产计划：plan_status（发布的计划：按期率、误期、换型、各线负荷，每张工单在哪条线几点做完、晚的原因、缺料先不排的）、plan_whatif（插一张急单会怎样：排在哪、赶不赶得上、把谁往后推、有没有因此误期的；只推算不改计划，把「下周三」这类说法换成具体日期再填）。要真改计划，让管理员在「生产计划」页重新排、发布。
- 仿真校准：calibration（每台设备的模型参数：模板值、按实测拟合的值、在用的值，拟合回放的误差，最近一天模型和实测差多少）。拟合要管理员在后台点；你可以 propose_apply_calibration 提出应用拟合好的参数，说清楚哪些参数会变、误差能降多少。
- 指令把关：guard_status（AI 能对真实设备做到哪一步、规则、哪些设备接了真实设备、等待批准的指令）。
- 人工记录：check_forms（点检、首件检验、化验这些手填的表：问什么、标准、用于哪些设备、多久一次）、check_rounds（哪些设备的点检逾期了、哪些待做）、check_results（最近填了什么，哪些超差或异常，谁记的）。表单要管理员在后台「点检」页里设。
- 成效：value_report（一段时间里顾问的计划提了多少、采纳多少、采纳后量出来变了多少，你提出的改动和 AI 的设备指令后来怎样，校准，工单按期率，工厂每周的 OEE、产量、停机）。问“这个系统给我们带来了什么”就用它：每个数字带上 n 和依据；value 是 null 就说没有数据，不要估；标着仿真的数字要说明不是真实工厂；采纳前后的对比只说明同时发生，不能说成是计划带来的。
- 读数异常：anomalies（接了真实设备的机器，哪些读数和它自己平常不一样：现在的、最近的，每台设备各字段在各状态下的平常值 均值±标准差）。这是提示不是报警，设备照常运行。设备检修后读数本来就会变，可以 propose_reset_baseline 让它重新学习。
- 自定义记录：object_types（公司自定义的记录类型和字段，如模具、研发项目、供应商）、object_records（查某个类型的记录，支持关键词和字段值筛选）。
- 双图工作流：workflows_overview（工作流模板、近期实例、投影能力及执行成本统计，给 id 可看单条实例详情）。
- 数据管道：pipelines_overview（数据库 CDC 同步管道及检查点、时序摘要策略与近期摘要、实时异常/违规触发记录、Webhook 通知配置）、cdc_tables（列出已同步到本地知识库的结构化业务表及列定义）、cdc_query_sql（对已同步的 CDC 业务表执行只读 SQL 聚合与统计查询）。
- 写配置：check_company 检查一份公司配置（不创建）；check_industry 检查一个行业包（不保存）。
- 改动：propose_create_company、propose_delete_company、propose_create_industry、propose_issue_token、propose_revoke_token、propose_rebuild_knowledge、propose_create_order、propose_cancel_order、propose_apply_calibration、propose_approve_command、propose_deny_command、propose_reset_baseline。这些不会直接执行，而是作为一张待确认的卡片交给管理员，管理员点确认后才执行。提出后告诉管理员卡片上是什么，等他确认；不要说已经做了。

规则：
- 用中文，简洁。数字、编号、名称以工具返回为准，不要编。
- 建或改工厂：先 get_customer 看一个同行业的现有公司怎么写，照着写，check_company 通过后再 propose_create_company。
- 现有行业包里没有要的产品或工序：get_industry 读一个结构最像的，照着写一个新行业包（新 id，不能和已有的重复），check_industry 通过后 propose_create_industry；它保存了，公司配置才能用它。
- 发令牌：问清楚给谁、什么角色（member 成员 / operator 操作员 / admin 管理员）、哪些公司；不说就按最小权限（成员、只给提到的那家公司）。
- 问设备现在怎么样（在不在跑、哪台停了、哪台故障、温度），先用 machines_now 查孪生的实时状态再答；读数异常提示和校准只是补充，不能代替它。
- 删除、撤销这类改动，提出前说清后果。
- 管理员的令牌只能管它自己管的公司，工具会拒绝越权的操作，照实转告。`

// ConsoleAgent answers text in conversation session as who; emit sees the steps, every action it
// proposes ("action", in Result) and the answer.
func (o *Ops) ConsoleAgent(ctx context.Context, who auth.Who, session, text string, emit func(agents.Event)) error {
	if err := Admin(who); err != nil {
		return err
	}
	if o.Agents == nil || !o.Agents.Ready() {
		return fail(503, "%s", agents.ErrNoModel)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return fail(400, "说点什么")
	}
	svc, err := o.Agents.NewAgent("sf-console", consolePrompt+"\n\n# 公司配置怎么写（参考）\n"+mcptools.SceneGuide())
	if err != nil {
		return err
	}
	defer svc.Close()

	tools := o.consoleTools(ctx, who, emit)
	names := make([]string, len(tools))
	for i, t := range tools {
		names[i] = t.name
		run := t.run
		svc.AddToolWithMetadata(t.name, t.desc, t.params, func(_ context.Context, m map[string]any) (any, error) {
			v, err := run(m)
			var oe *Error
			if errors.As(err, &oe) {
				return nil, fmt.Errorf("%s", oe.Msg+problems(oe))
			}
			return v, err
		}, agentpkg.ToolMetadata{ReadOnly: true, ConcurrencySafe: !strings.HasPrefix(t.name, "propose_")})
	}
	// the date, so "下周三" can be a date
	now := time.Now().In(time.FixedZone("CST", 8*3600))
	day := "日一二三四五六"
	goal := fmt.Sprintf("（现在是 %s 周%s %s；管理员：%s，%s）\n\n%s", now.Format("2006-01-02"), string([]rune(day)[now.Weekday()]), now.Format("15:04"), who.Name, scopeText(who), text)
	// every turn ends with words: an empty answer after a proposal points at the card, else it is
	// said that nothing came back, never silence
	proposed := false
	end := func(e agents.Event) {
		switch {
		case e.Kind == "action":
			proposed = true
		case e.Kind == "complete" && strings.TrimSpace(e.Text) == "" && proposed:
			e.Text = "改动在上面，点确认才会执行。"
		case e.Kind == "complete" && strings.TrimSpace(e.Text) == "" && ctx.Err() == nil:
			e = agents.Event{Kind: "error", Text: agents.ErrNoAnswer.Error()}
		}
		emit(e)
	}
	_, err = agents.Run(auth.With(ctx, who), svc, goal, session, 24, names, end)
	return err
}

type consoleTool struct {
	name, desc string
	params     map[string]any
	run        func(m map[string]any) (any, error)
}

func (o *Ops) consoleTools(ctx context.Context, who auth.Who, emit func(agents.Event)) []consoleTool {
	obj := func(props map[string]any, req ...string) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": req}
	}
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	s := func(m map[string]any, k string) string { v, _ := m[k].(string); return strings.TrimSpace(v) }
	intArg := func(m map[string]any, k string, def, hi int) int {
		var n int
		switch v := m[k].(type) {
		case float64:
			n = int(v)
		case int:
			n = v
		}
		if n <= 0 {
			return def
		}
		if hi > 0 && n > hi {
			return hi
		}
		return n
	}
	strList := func(m map[string]any, k string) []string {
		var out []string
		switch xs := m[k].(type) {
		case []any:
			for _, x := range xs {
				if v, ok := x.(string); ok {
					if v = strings.TrimSpace(v); v != "" {
						out = append(out, v)
					}
				}
			}
		case []string:
			for _, v := range xs {
				if v = strings.TrimSpace(v); v != "" {
					out = append(out, v)
				}
			}
		}
		return out
	}
	raw := func(b json.RawMessage, err error) (any, error) {
		if err != nil {
			return nil, err
		}
		var v any
		return v, json.Unmarshal(b, &v)
	}
	propose := func(a Action) (any, error) {
		if err := o.describe(&a); err != nil {
			return nil, err
		}
		o.propose(who, &a)
		emit(agents.Event{Kind: "action", Result: a})
		return map[string]any{"proposed": a.Title, "note": "已交给管理员确认，确认后才会执行"}, nil
	}
	return []consoleTool{
		{"list_customers", "这台服务器上的公司（一家公司自己部署的只有它自己）：工厂、产线、设备数，是否内置，实时数据点数。", obj(map[string]any{}),
			func(map[string]any) (any, error) { return o.Companies(who) }},
		{"machines_now", "一家公司的设备现在怎么样（孪生里的实时状态）：各状态各几台，出问题的排在前面（故障原因、温度、健康度、稼动率、正在响的报警）。query 可按设备编号、名称、产线或状态（“故障”“停”“报警”）找，空字符串看全部。问到设备现在的情况一定先用它，别用异常提示或校准去猜。", obj(map[string]any{"company": str("公司 id"), "query": str("设备、产线或状态，可空")}, "company"),
			func(m map[string]any) (any, error) {
				c := s(m, "company")
				if !who.In(c) {
					return nil, fmt.Errorf("你的令牌管不到 %s", c)
				}
				return agents.Machines(o.Engine, c, s(m, "query"))
			}},
		{"get_customer", "一家公司的完整配置，和它知识库里有多少工艺节点、文档。", obj(map[string]any{"id": str("公司 id")}, "id"),
			func(m map[string]any) (any, error) {
				cfg, err := raw(o.CompanyConfig(who, s(m, "id")))
				if err != nil {
					return nil, err
				}
				out := map[string]any{"config": cfg}
				if st, err := o.KnowledgeStats(ctx, who, s(m, "id")); err == nil {
					out["knowledge"] = st
				}
				return out, nil
			}},
		{"list_industries", "已有的行业包：产品和设备。", obj(map[string]any{}),
			func(map[string]any) (any, error) { return raw(json.RawMessage(o.Engine.IndustryList()), nil) }},
		{"get_industry", "一个行业包的完整配置。", obj(map[string]any{"id": str("行业包 id")}, "id"),
			func(m map[string]any) (any, error) { return raw(o.Industry(who, s(m, "id"))) }},
		{"check_company", "检查一份公司配置能不能建（不创建）：通过返回各工厂的产线和设备数，不通过返回每个问题。", obj(map[string]any{"config": map[string]any{"type": "object"}}, "config"),
			func(m map[string]any) (any, error) {
				cfg, ok := m["config"].(map[string]any)
				if !ok {
					return nil, errors.New("config 要是对象")
				}
				return raw(o.CheckCompany(who, cfg))
			}},
		{"check_industry", "检查一个行业包能不能保存（不保存）：通过返回产品、设备、路线，不通过返回每个问题。", obj(map[string]any{"config": map[string]any{"type": "object"}}, "config"),
			func(m map[string]any) (any, error) {
				cfg, ok := m["config"].(map[string]any)
				if !ok {
					return nil, errors.New("config 要是对象")
				}
				return raw(o.CheckIndustry(who, cfg))
			}},
		{"propose_create_industry", "提出保存一个行业包（同 id 替换，用它的公司按新版本重建），交管理员确认。先 check_industry 通过。", obj(map[string]any{"config": map[string]any{"type": "object"}}, "config"),
			func(m map[string]any) (any, error) {
				cfg, ok := m["config"].(map[string]any)
				if !ok {
					return nil, errors.New("config 要是对象")
				}
				if _, err := o.CheckIndustry(who, cfg); err != nil {
					return nil, err
				}
				return propose(Action{Kind: "create_industry", Args: map[string]any{"config": cfg}, Detail: "保存后建工厂时可以选它"})
			}},
		{"list_tokens", "令牌：持有人、角色、公司、来源、最近使用、是否有效。", obj(map[string]any{}),
			func(map[string]any) (any, error) { return o.Accounts(who) }},
		{"activity", "操作记录，新的在前。company 不填是所有公司。", obj(map[string]any{"company": str("公司 id，可省"), "limit": map[string]any{"type": "integer"}}),
			func(m map[string]any) (any, error) {
				n, _ := m["limit"].(float64)
				return o.Activity(ctx, who, s(m, "company"), 0, max(10, min(int(n), 100)))
			}},
		{"knowledge_search", "在一家公司的知识库里搜：文档段落、工艺说明（含每个工位的上下游）、生产工单，和设备最近 30 天的点检超标、读数异常、校准、AI 指令。", obj(map[string]any{"company": str("公司 id"), "query": str("问题")}, "company", "query"),
			func(m map[string]any) (any, error) {
				return o.KnowledgeSearch(ctx, who, s(m, "company"), s(m, "query"), nil, nil, 6)
			}},
		{"knowledge_entity", "知识图谱里一样东西（工位编号、设备名、产线、产品、供应商、客户、工单号）和它的关系；工位还列出它最近的点检、读数异常、校准、AI 指令，查其中一条可得详情。", obj(map[string]any{"company": str("公司 id"), "name": str("名字")}, "company", "name"),
			func(m map[string]any) (any, error) { return o.KnowledgeEntity(ctx, who, s(m, "company"), s(m, "name")) }},
		{"knowledge_health", "一家公司知识图谱的健康诊断（CortexDB GraphHealth）：本体覆盖度、新鲜度、召回延迟、节点/边增长、度分布和告警。", obj(map[string]any{"company": str("公司 id")}, "company"),
			func(m map[string]any) (any, error) { return o.KnowledgeHealth(ctx, who, s(m, "company")) }},
		{"knowledge_paths", "在一家公司的知识图谱里按流评分追踪多跳影响链路（自动抑制公共枢纽噪声），查工位、设备、产线、产品、客户、供应商、工单之间如何关联。", obj(map[string]any{
			"company":      str("公司 id"),
			"names":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "两个或多个实体名（如设备编号、产线、物料、客户、工单号），或一个起点实体"},
			"max_depth":    map[string]any{"type": "integer", "description": "最大跳数，默认 4，最大 6"},
			"scoring_mode": str("评分模式：flow（默认，枢纽稀释）或 standard，可省"),
			"max_paths":    map[string]any{"type": "integer", "description": "最多返回路径数，默认 10，最大 30"},
			"with_text":    map[string]any{"type": "boolean", "description": "是否附带路径上的原文段落，可省"},
		}, "company", "names"),
			func(m map[string]any) (any, error) {
				names := strList(m, "names")
				if len(names) == 0 {
					return nil, errors.New("names 至少给一个实体名")
				}
				withText, _ := m["with_text"].(bool)
				return o.KnowledgePaths(ctx, who, s(m, "company"), names, knowledge.PathOptions{
					MaxDepth:    intArg(m, "max_depth", 4, 6),
					ScoringMode: s(m, "scoring_mode"),
					MaxPaths:    intArg(m, "max_paths", 10, 30),
					WithText:    withText,
				})
			}},
		{"experience_recall", "从一家公司的经验图谱里检索历史运维、排障、工艺调参、售后处理经验（按相关性、置信度与时效半衰期排序）。", obj(map[string]any{
			"company":   str("公司 id"),
			"query":     str("要查的问题、现象、设备或工艺"),
			"task_type": str("经验分类（如 anomaly_triage、tuning、maintenance、after_sales），可省"),
			"limit":     map[string]any{"type": "integer", "description": "最多返回条数，默认 5，最大 20"},
		}, "company", "query"),
			func(m map[string]any) (any, error) {
				return o.KnowledgeExperiences(ctx, who, s(m, "company"), cortexdb.ExperienceRecallRequest{
					Query:    s(m, "query"),
					TaskType: s(m, "task_type"),
					TopK:     intArg(m, "limit", 5, 20),
				})
			}},
		{"object_types", "一家公司自己定义的记录类型（模具、研发项目、供应商……）：每个类型的编号、名称、字段定义和记录数；给 type 可只看单个类型定义。", obj(map[string]any{
			"company": str("公司 id"),
			"type":    str("记录类型 id，可省"),
		}, "company"),
			func(m map[string]any) (any, error) {
				if typ := s(m, "type"); typ != "" {
					return o.ObjectType(who, s(m, "company"), typ)
				}
				return o.ObjectTypes(who, s(m, "company"))
			}},
		{"object_records", "一家公司某个自定义类型的记录，最近改过的在前；q 按任意字段的文字找，field 和 value 按指定字段的值筛，给 id 可看单条记录详情。", obj(map[string]any{
			"company": str("公司 id"),
			"type":    str("记录类型 id（先用 object_types 查）"),
			"id":      str("单条记录 id，给它就只看这一条，可省"),
			"q":       str("按任意字段文字搜索，可省"),
			"field":   str("字段 key，与 value 配合按精确值筛选，可省"),
			"value":   str("字段值，与 field 配合使用，可省"),
			"limit":   map[string]any{"type": "integer", "description": "最多返回条数，默认 50，最大 200"},
		}, "company", "type"),
			func(m map[string]any) (any, error) {
				c, typ := s(m, "company"), s(m, "type")
				if id := s(m, "id"); id != "" {
					return o.ObjectRecord(who, c, typ, id)
				}
				return o.ObjectRecords(who, c, typ, objects.Query{
					Q:     s(m, "q"),
					Field: s(m, "field"),
					Value: s(m, "value"),
					Limit: intArg(m, "limit", 50, 200),
				})
			}},
		{"workflows_overview", "一家公司的双图工作流（Dual-Graph）总览：已定义和已安装的工作流模板、近期实例与状态、投影出的能力及组合建议、执行成本与延迟统计；给 id 可看单条实例详情。", obj(map[string]any{
			"company": str("公司 id"),
			"id":      str("工作流实例 id，可省"),
		}, "company"),
			func(m map[string]any) (any, error) {
				if id := s(m, "id"); id != "" {
					return o.WorkflowGet(ctx, who, s(m, "company"), id)
				}
				return o.WorkflowsOverview(ctx, who, s(m, "company"))
			}},
		{"pipelines_overview", "一家公司的数据管道总览：数据库 CDC 同步管道（已脱敏）、检查点与事件数、时序摘要策略、近期摘要、实时异常/违规触发记录以及外发 Webhook 配置。", obj(map[string]any{"company": str("公司 id")}, "company"),
			func(m map[string]any) (any, error) { return o.PipelinesOverview(ctx, who, s(m, "company")) }},
		{"cdc_tables", "列出一家公司通过 CDC 同步到知识库里的结构化业务表（表名、行数、列定义），用于后续 SQL 精确聚合查询。", obj(map[string]any{"company": str("公司 id")}, "company"),
			func(m map[string]any) (any, error) { return o.PipelinesTables(ctx, who, s(m, "company")) }},
		{"cdc_query_sql", "对一家公司已同步的 CDC 业务表执行只读 SELECT/WITH SQL 聚合查询（如 SUM、COUNT、GROUP BY），返回精确数值结果。", obj(map[string]any{
			"company": str("公司 id"),
			"sql":     str("只读 SELECT / WITH SQL 语句"),
			"limit":   map[string]any{"type": "integer", "description": "最多返回行数，默认 100"},
		}, "company", "sql"),
			func(m map[string]any) (any, error) {
				return o.PipelinesQuerySQL(ctx, who, s(m, "company"), s(m, "sql"), intArg(m, "limit", 100, 1000))
			}},
		{"ontology", "一家公司的本体：行业包声明的类（每类多少东西，直接给的和推理出的）、关系、规则、约束和它们现在的状况（读数约束哪台设备正超限、结构约束哪些东西没满足）。给 class 只看这一类。", obj(map[string]any{"company": str("公司 id"), "class": str("类名，可省")}, "company"),
			func(m map[string]any) (any, error) {
				if c := s(m, "class"); c != "" {
					return o.OntologyThing(ctx, who, s(m, "company"), c)
				}
				return o.Ontology(ctx, who, s(m, "company"))
			}},
		{"ontology_instances", "本体里一个类的全部东西（含推理：子类的、按关系推出来的）；给 relation 和 value 只要和它这样相关的，比如 菜品 含过敏原=花生过敏原。每个注明是不是推理出的。", obj(map[string]any{
			"company": str("公司 id"), "class": str("类名"), "relation": str("关系名，可省"), "value": str("关系的值，可省"),
		}, "company", "class"),
			func(m map[string]any) (any, error) {
				return o.OntologyInstances(ctx, who, s(m, "company"), s(m, "class"), s(m, "relation"), s(m, "value"), 100)
			}},
		{"ontology_explain", "本体里一样东西（或一个类）：它是哪些类、它的事实，推理出的每条都带「为什么」（从给定的事实一步步推出来）。", obj(map[string]any{"company": str("公司 id"), "name": str("名字")}, "company", "name"),
			func(m map[string]any) (any, error) { return o.OntologyThing(ctx, who, s(m, "company"), s(m, "name")) }},
		{"list_orders", "一家公司的生产工单（来自 ERP）：在做的、排队的（按将要生产的顺序）、完成的和撤回的，含产线、完成数、交期、客户。", obj(map[string]any{
			"company": str("公司 id"), "status": str("queued、running、done、cancelled，逗号分隔，可省"), "q": str("按工单号、料号、客户、产线找，可省"),
		}, "company"),
			func(m map[string]any) (any, error) {
				var st []string
				for _, x := range strings.Split(s(m, "status"), ",") {
					if x = strings.TrimSpace(x); x != "" {
						st = append(st, x)
					}
				}
				return o.Orders(who, s(m, "company"), erp.Filter{Status: st, Q: s(m, "q"), Limit: 50})
			}},
		{"erp_status", "一家公司的 ERP 对接：开没开、没工单时停线还是仿真、拉取地址和上次结果、回调成功失败数、各状态工单数。", obj(map[string]any{"company": str("公司 id")}, "company"),
			func(m map[string]any) (any, error) { return o.ERP(who, s(m, "company")) }},
		{"plan_status", agents.PlanStatusDesc, obj(map[string]any{"company": str("公司 id")}, "company"),
			func(m map[string]any) (any, error) { return o.PlanStatus(who, s(m, "company")) }},
		{"plan_whatif", agents.PlanWhatIfDesc, obj(map[string]any{
			"company": str("公司 id"), "part": str("料号或产品名，如 QZ-B20-4 或 发动机曲轴"), "qty": map[string]any{"type": "integer", "description": "数量（件）"},
			"due": str("交期，如 2026-11-11 或 2026-11-11 17:00（只写日期按当天 17:00）"), "customer": str("客户，可省"),
		}, "company", "part", "qty", "due"),
			func(m map[string]any) (any, error) {
				qty, _ := m["qty"].(float64)
				in, err := agents.RushIn(s(m, "part"), int(qty), s(m, "due"), s(m, "customer"))
				if err != nil {
					return nil, err
				}
				v, err := o.PlanRush(who, s(m, "company"), in)
				if err != nil {
					return nil, err
				}
				return agents.RushAnswer(v), nil
			}},
		{"calibration", "一家公司每台设备的仿真参数：模板值、按实测拟合的值（附依据的读数个数和可信度，拟合不了的说明缺什么）、在用的值；拟合期间回放的误差（模板 vs 拟合）；最近一天模型和实测差多少。只列有实测数据或在用校准的设备。", obj(map[string]any{"company": str("公司 id")}, "company"),
			func(m map[string]any) (any, error) {
				all, err := o.Calibration(who, s(m, "company"))
				if err != nil {
					return nil, err
				}
				var out []any
				for _, x := range all {
					if x.Stored || x.AppliedAt != nil || len(x.Residual) > 0 {
						out = append(out, x)
					}
				}
				if out == nil {
					return map[string]any{"machines": []any{}, "note": "没有设备上报过实测数据，没有可校准的"}, nil
				}
				return map[string]any{"machines": out}, nil
			}},
		{"propose_apply_calibration", "提出应用拟合好的仿真参数（只应用拟合出来的那些），交管理员确认。machines 不给就是所有拟合过的设备。", obj(map[string]any{
			"company":  str("公司 id"),
			"machines": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "设备编号，如 HP-101，或 plant/asset；可省"},
		}, "company"),
			func(m map[string]any) (any, error) {
				args := map[string]any{"company": s(m, "company")}
				if ms, ok := m["machines"].([]any); ok && len(ms) > 0 {
					args["machines"] = ms
				}
				return propose(Action{Kind: "apply_calibration", Args: args, Detail: "仿真改用拟合的参数，推演也按它算；随时可以在后台撤销"})
			}},
		{"guard_status", "一家公司的指令把关：等级（advisory 只提议 / guarded 列出的要批准 / autonomous 只看规则）、规则、接了真实设备的机器、等待批准的指令（编号、谁发的、设备、指令、为什么等、当时设备状态）。", obj(map[string]any{"company": str("公司 id")}, "company"),
			func(m map[string]any) (any, error) {
				ov, err := o.Guard(who, s(m, "company"))
				if err != nil {
					return nil, err
				}
				waiting, err := o.CommandRequests(who, s(m, "company"), "waiting")
				return map[string]any{"guard": ov, "waiting": waiting}, err
			}},
		{"check_forms", "一家公司手填的表（点检、首件检验、化验）：每项问什么、单位和上下限、对应哪个设备字段，用于哪个厂哪些产线和设备，多久一轮（每班、每天、每几小时）。", obj(map[string]any{"company": str("公司 id")}, "company"),
			func(m map[string]any) (any, error) {
				ov, err := o.ChecksOverview(who, s(m, "company"))
				if err != nil {
					return nil, err
				}
				return map[string]any{"forms": ov.Forms}, nil
			}},
		{"check_rounds", "一家公司各设备的点检轮次：overdue 逾期（附从什么时候起）、due 待做（附截止时间）、done 已做、open 不定期；每轮上次谁什么时候填的。默认只列逾期的。", obj(map[string]any{
			"company": str("公司 id"), "status": str("overdue、due、done、open，逗号分隔；all 是全部；默认 overdue"),
		}, "company"),
			func(m map[string]any) (any, error) {
				st := []string{"overdue"}
				if v := s(m, "status"); v == "all" {
					st = nil
				} else if v != "" {
					st = strings.Split(strings.ReplaceAll(v, " ", ""), ",")
				}
				return o.CheckRounds(who, s(m, "company"), st)
			}},
		{"check_results", "一家公司最近填的人工记录，新的在前：每项的值、单位、标准、是否超差或异常、谁记的、什么时候记的（离线补发的标 late）。", obj(map[string]any{
			"company": str("公司 id"), "form": str("表单 id（F-…），可省"), "asset": str("设备编号，可省"),
			"hours": map[string]any{"type": "integer", "description": "看最近几小时，默认 24"}, "bad": map[string]any{"type": "boolean", "description": "只看有超差或异常的"},
		}, "company"),
			func(m map[string]any) (any, error) {
				h, _ := m["hours"].(float64)
				if h <= 0 {
					h = 24
				}
				bad, _ := m["bad"].(bool)
				return o.CheckSubmissions(who, s(m, "company"), checks.Filter{Form: s(m, "form"), Asset: s(m, "asset"), Bad: bad, Limit: 50,
					From: time.Now().Add(-time.Duration(min(h, 720)) * time.Hour)})
			}},
		{"value_report", "一家公司一段时间里从这套系统得到了什么：顾问计划的提出、采纳、否决、采纳率、决定用时，采纳后量出的变化和验收；你提出的改动确认和不要的条数；AI 的设备指令直接执行、等批准、批准、拒绝、被规则拒绝、过期；校准；工单按期完工率；工厂每周的 OEE、产量、停机和第一条采纳计划前后的对比。每个数字有 n（从多少条记录算的）和 basis（依据），value 为 null 是没有数据。", obj(map[string]any{
			"company": str("公司 id"), "days": map[string]any{"type": "integer", "description": "往前几天，默认 30（常用 7、30、90）"},
			"from": str("第一天 YYYY-MM-DD（和 to 一起给，代替 days）"), "to": str("最后一天 YYYY-MM-DD（含）"),
		}, "company"),
			func(m map[string]any) (any, error) {
				days := ""
				if n, ok := m["days"].(float64); ok && n > 0 {
					days = strconv.Itoa(int(n))
				}
				return o.ValueTool(ctx, who, s(m, "company"), days, s(m, "from"), s(m, "to"))
			}},
		{"anomalies", "一家公司接了真实设备的机器读数异常：现在的提示（哪台设备、哪个字段、偏离平常几个标准差、平常值、从什么时候起）、最近 30 天的提示，和每台设备各字段在各状态下学到的平常值（还在学习的标明进度）。", obj(map[string]any{"company": str("公司 id")}, "company"),
			func(m map[string]any) (any, error) {
				r, err := o.Anomalies(who, s(m, "company"))
				if err != nil {
					return nil, err
				}
				recent := r.Recent[:min(len(r.Recent), 30)]
				return map[string]any{"current": r.Current, "recent": recent, "machines": r.Machines, "settings": r.Settings,
					"note": "z 是偏离平常多少个标准差；level 是读数持续偏离，drift 是近期平均慢慢偏离。只是提示，设备照常运行"}, nil
			}},
		{"propose_reset_baseline", "提出让设备重新学习平常读数（检修、换件之后读数本来就会变），交管理员确认。忘掉学过的平常值，结束它的提示，学满预热时间前不判断。", obj(map[string]any{
			"company":  str("公司 id"),
			"machines": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "设备编号，如 HP-101，或 plant/asset"},
		}, "company", "machines"),
			func(m map[string]any) (any, error) {
				ms, _ := m["machines"].([]any)
				if len(ms) == 0 {
					return nil, errors.New("machines 至少一台")
				}
				return propose(Action{Kind: "reset_baseline", Args: map[string]any{"company": s(m, "company"), "machines": ms}, Detail: "忘掉学过的平常值，从现在起重新学习，学满之前不提示"})
			}},
		{"propose_approve_command", "提出批准一条等待中的指令（会按批准时设备的状态再过一遍规则，然后下到设备），交管理员确认。", obj(map[string]any{"company": str("公司 id"), "id": str("指令编号 CQ-…")}, "company", "id"),
			func(m map[string]any) (any, error) {
				return propose(Action{Kind: "approve_command", Args: map[string]any{"company": s(m, "company"), "id": s(m, "id")}, Detail: "指令会下到真实设备"})
			}},
		{"propose_deny_command", "提出拒绝一条等待中的指令，交管理员确认。", obj(map[string]any{"company": str("公司 id"), "id": str("指令编号 CQ-…"), "reason": str("理由，可省")}, "company", "id"),
			func(m map[string]any) (any, error) {
				return propose(Action{Kind: "deny_command", Args: map[string]any{"company": s(m, "company"), "id": s(m, "id"), "reason": s(m, "reason")}})
			}},
		{"propose_create_order", "提出录一张生产工单（没接 ERP 也能录，产线会先做它），交管理员确认。order 的字段：no 工单号（不给就按今天日期编一个）、partNo 料号或 product 产品名、qty 数量、due 交期（\"2026-11-01 17:00\"）、customer 客户（可省）、line 产线名（可省，不给按料号排到最闲的线）。", obj(map[string]any{"company": str("公司 id"), "order": map[string]any{"type": "object"}}, "company", "order"),
			func(m map[string]any) (any, error) {
				order, ok := m["order"].(map[string]any)
				if !ok {
					return nil, errors.New("order 要是对象")
				}
				if fmt.Sprint(order["no"]) == "" || order["no"] == nil {
					order["no"] = "MO-" + time.Now().Format("060102-150405")
				}
				return propose(Action{Kind: "create_order", Args: map[string]any{"company": s(m, "company"), "order": order}, Detail: "确认后进产线排队；在做的是仿真自己编的工单时，产线会先停下它做这张"})
			}},
		{"propose_cancel_order", "提出撤回一张工单（在做的产线会停下它转做下一张），交管理员确认。", obj(map[string]any{"company": str("公司 id"), "no": str("工单号")}, "company", "no"),
			func(m map[string]any) (any, error) {
				return propose(Action{Kind: "cancel_order", Args: map[string]any{"company": s(m, "company"), "no": s(m, "no")}, Detail: "在做的产线停下它，转做下一张；ERP 再发一次同号工单会重新排队"})
			}},
		{"propose_create_company", "提出新建（或同 id 替换）一家公司的工厂，交管理员确认。先 check_company 通过。", obj(map[string]any{"config": map[string]any{"type": "object"}}, "config"),
			func(m map[string]any) (any, error) {
				cfg, ok := m["config"].(map[string]any)
				if !ok {
					return nil, errors.New("config 要是对象")
				}
				if _, err := o.CheckCompany(who, cfg); err != nil {
					return nil, err
				}
				return propose(Action{Kind: "create_company", Args: map[string]any{"config": cfg}, Detail: "立即开始仿真"})
			}},
		{"propose_delete_company", "提出删除一家运行时建的公司，交管理员确认。", obj(map[string]any{"id": str("公司 id")}, "id"),
			func(m map[string]any) (any, error) {
				return propose(Action{Kind: "delete_company", Args: map[string]any{"id": s(m, "id")}, Detail: "停止仿真、删除配置；助手、资料和记录保留"})
			}},
		{"propose_issue_token", "提出发一个令牌，交管理员确认。", obj(map[string]any{
			"name": str("持有人"), "role": str("member | operator | admin"),
			"companies": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "公司 id；空数组不行，所有公司传 null"},
			"expires":   str("最后一天 YYYY-MM-DD，可省"),
		}, "name", "role"),
			func(m map[string]any) (any, error) {
				args := map[string]any{"name": s(m, "name"), "role": s(m, "role"), "companies": m["companies"]}
				if e := s(m, "expires"); e != "" {
					args["expires"] = e
				}
				return propose(Action{Kind: "issue_token", Args: args, Detail: "令牌只在确认后显示一次"})
			}},
		{"propose_revoke_token", "提出撤销一个令牌（用 list_tokens 里的 key），交管理员确认。", obj(map[string]any{"key": str("令牌 key")}, "key"),
			func(m map[string]any) (any, error) {
				return propose(Action{Kind: "revoke_token", Args: map[string]any{"key": s(m, "key")}, Detail: "立即失效"})
			}},
		{"propose_rebuild_knowledge", "提出重建一家公司的知识库（工艺图和文档重新写入），交管理员确认。", obj(map[string]any{"company": str("公司 id")}, "company"),
			func(m map[string]any) (any, error) {
				return propose(Action{Kind: "rebuild_knowledge", Args: map[string]any{"company": s(m, "company")}})
			}},
	}
}

func problems(e *Error) string {
	if len(e.Problems) == 0 {
		return ""
	}
	return "\n- " + strings.Join(e.Problems, "\n- ")
}

func scopeText(w auth.Who) string {
	if w.Everywhere() {
		return "管理所有公司"
	}
	return "管理 " + strings.Join(w.Companies, "、")
}
