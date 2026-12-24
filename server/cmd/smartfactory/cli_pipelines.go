package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/liliang-cn/cortexdb/v2/pkg/cortexdb"

	"smartfactory/internal/client"
	"smartfactory/internal/pipelines"
)

type optBool struct {
	set bool
	val bool
}

func (b *optBool) String() string { return fmt.Sprint(b.val) }
func (b *optBool) Set(s string) error {
	v, err := strconv.ParseBool(s)
	if err != nil {
		return err
	}
	b.set, b.val = true, v
	return nil
}
func (b *optBool) IsBoolFlag() bool { return true }

// cliPipelines manages a company's CDC sync pipelines, SQL tables, time-series automation, and webhooks from the CLI.
func cliPipelines(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pipelines", flag.ExitOnError)
	id := fs.String("id", "", "pipeline id")
	name := fs.String("name", "", "pipeline name")
	driver := fs.String("driver", "postgres", "postgres | mysql | sqlite")
	mode := fs.String("mode", "poll", "realtime | poll")
	dsn := fs.String("dsn", "", "database connection string")
	schema := fs.String("schema", "", "database schema")
	pub := fs.String("publication", "", "Postgres logical replication publication")
	slot := fs.String("slot", "", "Postgres logical replication slot")
	every := fs.Int("every", 0, "poll or digest interval in minutes")
	window := fs.Int("window", 0, "series digest window in hours")
	cooldown := fs.Int("cooldown", 0, "realtime trigger cooldown in minutes")
	enableDigest := fs.Bool("digest", false, "enable scheduled time-series digest")
	enableTrigger := fs.Bool("trigger", false, "enable realtime anomaly/violation trigger")
	autoTriage := fs.Bool("triage", true, "auto-run factory_triage workflow on trigger")
	limit := fs.Int("limit", 100, "SQL query row limit")
	whURL := fs.String("url", "", "webhook URL (http/https)")
	whFormat := fs.String("format", "", "webhook format: generic | wecom | dingtalk | feishu")
	whSecret := fs.String("secret", "", "webhook HMAC-SHA256 signing secret")
	var whEnabled, whOnTrigger, whOnDigest, whOnGuard optBool
	fs.Var(&whEnabled, "enabled", "enable outbound webhook")
	fs.Var(&whOnTrigger, "on-trigger", "send webhook on realtime anomaly/violation trigger")
	fs.Var(&whOnDigest, "on-digest", "send webhook on scheduled time-series digest")
	fs.Var(&whOnGuard, "on-guard", "send webhook on pending guard writeback approval")
	rest := flags(fs, args)
	if len(rest) == 0 {
		return errors.New("smartfactory pipelines <company> [cdc add|introspect|sign|start|stop|sync|rm | tables | query \"SELECT ...\" | series set|digest | webhook set|test]")
	}
	c, err := connect()
	if err != nil {
		return err
	}
	company := client.Q(rest[0])
	base := "/api/pipelines/" + company
	section := ""
	if len(rest) > 1 {
		section = rest[1]
	}

	var raw json.RawMessage
	switch section {
	case "":
		if err := c.Do(ctx, "GET", base, nil, &raw); err != nil {
			return err
		}
		if asJSON {
			return printJSON(raw)
		}
		var ov pipelines.Overview
		json.Unmarshal(raw, &ov)
		fmt.Println(bold("CDC 数据同步"))
		if len(ov.CDC) == 0 {
			fmt.Println("  （无）")
		} else {
			rows := make([][]string, len(ov.CDC))
			for i, p := range ov.CDC {
				state := "已停止"
				if p.Running {
					state = green("实时运行")
				} else if p.Enabled {
					state = blue(fmt.Sprintf("每 %dm", p.EveryMinutes))
				} else if !p.Signed {
					state = dim("待签字")
				}
				rows[i] = []string{p.ID, p.Name, p.Driver + "/" + p.Mode, state, fmt.Sprint(p.EventsTotal), p.LastError}
			}
			table([]string{"ID", "名称", "方式", "状态", "事件数", "错误"}, rows)
		}
		onOff := func(b bool) string {
			if b {
				return green("开")
			}
			return dim("关")
		}
		fmt.Printf("\n%s 定时汇总：%s（每 %d 分钟，窗口 %d 小时） · 实时触发：%s（冷却 %d 分钟，自动研判 %s）\n",
			bold("时序自动化"), onOff(ov.Series.Digest.Enabled), ov.Series.Digest.EveryMinutes, ov.Series.Digest.WindowHours,
			onOff(ov.Series.Trigger.Enabled), ov.Series.Trigger.CooldownMinutes, onOff(ov.Series.Trigger.AutoTriage))
		if len(ov.SeriesRuns) > 0 {
			fmt.Println("  最近汇总：" + ov.SeriesRuns[0].Summary)
		}
		if len(ov.Events) > 0 {
			fmt.Printf("  最近触发：%s %s/%s（%s）\n", ov.Events[0].Kind, ov.Events[0].Plant, ov.Events[0].Asset, ov.Events[0].Action)
		}
		whSecretState := dim("无签名")
		if ov.Webhook.HasSecret {
			whSecretState = green("已配置 HMAC")
		}
		fmt.Printf("\n%s 状态：%s · 格式：%s · %s · 已发 %d / 失败 %d\n",
			bold("Webhook 通知"), onOff(ov.Webhook.Enabled), ov.Webhook.Format, whSecretState, ov.Webhook.SentCount, ov.Webhook.FailedCount)
		if ov.Webhook.URL != "" {
			fmt.Println("  目标：" + ov.Webhook.URL)
		}
		if ov.Webhook.LastError != "" {
			fmt.Println("  最近错误：" + ov.Webhook.LastError)
		}
	case "cdc":
		if len(rest) < 3 {
			return errors.New("smartfactory pipelines <company> cdc add|introspect|sign|start|stop|sync|rm ...")
		}
		verb := rest[2]
		pid := ""
		if len(rest) > 3 {
			pid = client.Q(rest[3])
		}
		switch verb {
		case "add":
			in := pipelines.CDCInput{
				ID: *id, Name: *name, Driver: *driver, Mode: *mode, DSN: *dsn,
				Schema: *schema, Publication: *pub, Slot: *slot, EveryMinutes: *every,
			}
			if err := c.Do(ctx, "POST", base+"/cdc", in, &raw); err != nil {
				return err
			}
		case "introspect", "sign", "start", "stop", "sync":
			if pid == "" {
				return fmt.Errorf("smartfactory pipelines <company> cdc %s <id>", verb)
			}
			if err := c.Do(ctx, "POST", fmt.Sprintf("%s/cdc/%s/%s", base, pid, verb), nil, &raw); err != nil {
				return err
			}
		case "rm", "delete":
			if pid == "" {
				return errors.New("smartfactory pipelines <company> cdc rm <id>")
			}
			if err := c.Do(ctx, "DELETE", fmt.Sprintf("%s/cdc/%s", base, pid), nil, &raw); err != nil {
				return err
			}
		default:
			return fmt.Errorf("pipelines cdc %s：用 add、introspect、sign、start、stop、sync、rm", verb)
		}
		if asJSON {
			return printJSON(raw)
		}
		fmt.Printf("%s 完成\n", green("✓"))
	case "series":
		if len(rest) < 3 {
			return errors.New("smartfactory pipelines <company> series set|digest")
		}
		switch rest[2] {
		case "set":
			var ov pipelines.Overview
			if err := c.Do(ctx, "GET", base, nil, &ov); err != nil {
				return err
			}
			pol := ov.Series
			pol.Digest.Enabled = *enableDigest
			if *every > 0 {
				pol.Digest.EveryMinutes = *every
			}
			if *window > 0 {
				pol.Digest.WindowHours = *window
			}
			pol.Trigger.Enabled = *enableTrigger
			if *cooldown > 0 {
				pol.Trigger.CooldownMinutes = *cooldown
			}
			pol.Trigger.AutoTriage = *autoTriage
			if err := c.Do(ctx, "PUT", base+"/series", pol, &raw); err != nil {
				return err
			}
			if asJSON {
				return printJSON(raw)
			}
			fmt.Printf("%s 已保存时序自动化策略\n", green("✓"))
		case "digest":
			if err := c.Do(ctx, "POST", base+"/series/digest", nil, &raw); err != nil {
				return err
			}
			if asJSON {
				return printJSON(raw)
			}
			var r pipelines.SeriesRun
			json.Unmarshal(raw, &r)
			fmt.Printf("%s %s\n", green("✓"), strings.TrimSpace(r.Summary))
		default:
			return fmt.Errorf("pipelines series %s：用 set、digest", rest[2])
		}
	case "tables":
		if err := c.Do(ctx, "GET", base+"/tables", nil, &raw); err != nil {
			return err
		}
		if asJSON {
			return printJSON(raw)
		}
		var tables []cortexdb.ImportedTable
		json.Unmarshal(raw, &tables)
		if len(tables) == 0 {
			fmt.Println("（暂无已同步的 CDC 数据表）")
			return nil
		}
		rows := make([][]string, len(tables))
		for i, t := range tables {
			cols := make([]string, len(t.Columns))
			for j, col := range t.Columns {
				cols[j] = fmt.Sprintf("%s(%s)", col.Name, col.Type)
			}
			rows[i] = []string{t.Name, fmt.Sprint(t.RowCount), strings.Join(cols, ", "), t.ImportedAt}
		}
		table([]string{"表名", "行数", "列", "更新时间"}, rows)
	case "query":
		if len(rest) < 3 {
			return errors.New("smartfactory pipelines <company> query \"SELECT ...\"")
		}
		sqlText := strings.Join(rest[2:], " ")
		body := map[string]any{"sql": sqlText, "limit": *limit}
		if err := c.Do(ctx, "POST", base+"/tables/query", body, &raw); err != nil {
			return err
		}
		if asJSON {
			return printJSON(raw)
		}
		var res cortexdb.ImportedTableQueryResponse
		json.Unmarshal(raw, &res)
		rows := make([][]string, len(res.Rows))
		for i, r := range res.Rows {
			out := make([]string, len(r))
			for j, v := range r {
				if v == nil {
					out[j] = "NULL"
				} else {
					out[j] = fmt.Sprint(v)
				}
			}
			rows[i] = out
		}
		table(res.Columns, rows)
		if res.Truncated {
			fmt.Printf("（仅展示前 %d 行，已截断）\n", res.RowCount)
		}
	case "webhook":
		if len(rest) < 3 {
			return errors.New("smartfactory pipelines <company> webhook set|test ...")
		}
		switch rest[2] {
		case "set":
			var ov pipelines.Overview
			if err := c.Do(ctx, "GET", base, nil, &ov); err != nil {
				return err
			}
			in := pipelines.WebhookInput{
				Enabled:        ov.Webhook.Enabled,
				URL:            ov.Webhook.URL,
				Format:         ov.Webhook.Format,
				OnTrigger:      ov.Webhook.OnTrigger,
				OnDigest:       ov.Webhook.OnDigest,
				OnGuardPending: ov.Webhook.OnGuardPending,
			}
			if *whURL != "" {
				in.URL = *whURL
			}
			if *whFormat != "" {
				in.Format = *whFormat
			}
			if *whSecret != "" {
				in.Secret = *whSecret
			}
			if whEnabled.set {
				in.Enabled = whEnabled.val
			}
			if whOnTrigger.set {
				in.OnTrigger = whOnTrigger.val
			}
			if whOnDigest.set {
				in.OnDigest = whOnDigest.val
			}
			if whOnGuard.set {
				in.OnGuardPending = whOnGuard.val
			}
			if err := c.Do(ctx, "PUT", base+"/webhook", in, &raw); err != nil {
				return err
			}
			if asJSON {
				return printJSON(raw)
			}
			fmt.Printf("%s 已保存 Webhook 配置\n", green("✓"))
		case "test":
			if err := c.Do(ctx, "POST", base+"/webhook/test", nil, &raw); err != nil {
				return err
			}
			if asJSON {
				return printJSON(raw)
			}
			fmt.Printf("%s Webhook 测试发送成功\n", green("✓"))
		default:
			return fmt.Errorf("pipelines webhook %s：用 set、test", rest[2])
		}
	default:
		return fmt.Errorf("pipelines %s：用 cdc、tables、query、series 或 webhook", section)
	}
	return nil
}
