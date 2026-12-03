package agents

import "testing"

func TestAnAnswerWrittenAsATaskCompleteCallIsUnwrapped(t *testing.T) {
	for in, want := range map[string]string{
		`<result name="task_complete"> 订单 SO-26-1101 部分发货。</result>`: "订单 SO-26-1101 部分发货。",
		"<result name=\"task_complete\">第一行\n第二行":                    "第一行\n第二行",
		"订单 SO-26-1101 部分发货。":                                        "订单 SO-26-1101 部分发货。",
		"答复里提到 <result> 标签":                                          "答复里提到 <result> 标签",
	} {
		if got := unwrap(in); got != want {
			t.Errorf("unwrap(%q) = %q, want %q", in, got, want)
		}
	}
}
