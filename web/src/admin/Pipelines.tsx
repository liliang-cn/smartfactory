import { Fragment, useCallback, useEffect, useState } from 'react';
import { toast } from 'sonner';
import {
  ActivityIcon, BellIcon, DatabaseIcon, LoaderCircleIcon, PenLineIcon, PlayIcon, PlusIcon, RefreshCwIcon, SendIcon, SquareIcon, Table2Icon, Trash2Icon, ZapIcon,
} from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Textarea } from '@/components/ui/textarea';
import { cn } from '@/lib/utils';
import * as api from './api';
import { Panel } from './Panel';

const MASK_LABEL: Record<api.CDCMaskAction, string> = {
  keep: '原样', mask: '遮盖', hash: '哈希', generalize: '区间', pseudonymize: '代号', redact: '抹掉', drop: '不读',
};
const MASK_ACTIONS = Object.keys(MASK_LABEL) as api.CDCMaskAction[];
const WEBHOOK_FORMATS: { value: api.WebhookFormat; label: string }[] = [
  { value: 'generic', label: '通用 JSON' },
  { value: 'wecom', label: '企业微信' },
  { value: 'dingtalk', label: '钉钉' },
  { value: 'feishu', label: '飞书' },
];
const DEFAULT_WEBHOOK: api.WebhookView = {
  enabled: false, url: '', format: 'generic',
  on_trigger: true, on_digest: false, on_guard_pending: true,
  has_secret: false, sent_count: 0, failed_count: 0,
};
const fmtTime = (iso?: string) => (iso ? new Date(iso).toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '—');
const fmtCell = (v: unknown) => {
  if (v === null || v === undefined) return '—';
  if (typeof v === 'object') return JSON.stringify(v);
  return String(v);
};

function Toggle({ checked, disabled, onChange }: { checked: boolean; disabled?: boolean; onChange(v: boolean): void }) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      disabled={disabled}
      onClick={() => onChange(!checked)}
      className={cn(
        'relative inline-flex h-5 w-9 shrink-0 items-center rounded-full transition-colors disabled:opacity-50',
        checked ? 'bg-primary' : 'bg-border',
      )}
    >
      <span className={cn('inline-block size-4 rounded-full bg-card shadow-sm transition-transform', checked ? 'translate-x-[18px]' : 'translate-x-0.5')} />
    </button>
  );
}

export function PipelinesPanel({ company, admin }: { company: string; admin: boolean }) {
  const [ov, setOv] = useState<api.PipelinesOverview | null>(null);
  const [error, setError] = useState<string>();
  const [adding, setAdding] = useState(false);
  const [busy, setBusy] = useState<string | null>(null);
  const [openPlan, setOpenPlan] = useState<string | null>(null);
  const [form, setForm] = useState<api.CDCInput>({
    name: '', driver: 'postgres', mode: 'realtime', dsn: '', schema: '', publication: '', slot: '', every_minutes: 5,
  });
  const [tablesText, setTablesText] = useState('');
  const [pol, setPol] = useState<api.SeriesPolicy | null>(null);
  const [wh, setWh] = useState<api.WebhookView>(DEFAULT_WEBHOOK);
  const [whSecret, setWhSecret] = useState('');

  // Imported tables & SQL query state
  const [tables, setTables] = useState<api.ImportedTableInfo[] | null>(null);
  const [sqlText, setSqlText] = useState('');
  const [sqlResult, setSqlResult] = useState<api.SQLQueryResult | null>(null);
  const [sqlError, setSqlError] = useState<string>();

  const load = useCallback(() => {
    api.pipelines(company).then((v) => {
      setOv(v);
      setPol(v.series);
      setWh(v.webhook ?? DEFAULT_WEBHOOK);
      setError(undefined);
    }, (e: Error) => setError(e.message));
  }, [company]);

  useEffect(load, [load]);

  const act = async (key: string, fn: () => Promise<unknown>, okMsg?: string) => {
    setBusy(key);
    try {
      await fn();
      if (okMsg) toast.success(okMsg);
      load();
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setBusy(null);
    }
  };

  const loadTables = async () => {
    setBusy('tables');
    try {
      const list = await api.cdcTables(company);
      setTables(list);
      if (list.length > 0 && !sqlText.trim()) {
        setSqlText(`SELECT * FROM ${list[0].name} LIMIT 20`);
      }
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setBusy(null);
    }
  };

  const runSQL = async () => {
    const q = sqlText.trim();
    if (!q) return;
    setBusy('sql');
    setSqlError(undefined);
    try {
      setSqlResult(await api.cdcQuerySQL(company, q, 100));
    } catch (e) {
      setSqlResult(null);
      setSqlError((e as Error).message);
    } finally {
      setBusy(null);
    }
  };

  if (error) return <Panel title="数据同步与时序自动化"><p className="text-[13px] text-destructive">{error}</p></Panel>;
  if (!ov || !pol) return <Panel title="数据同步与时序自动化"><div className="grid h-24 place-items-center"><LoaderCircleIcon className="animate-spin text-muted-foreground" /></div></Panel>;

  const sqlCols = sqlResult
    ? (sqlResult.columns.length > 0
      ? sqlResult.columns
      : (sqlResult.rows.length > 0 && !Array.isArray(sqlResult.rows[0]) ? Object.keys(sqlResult.rows[0]) : []))
    : [];

  return (
    <div className="grid gap-5">
      <Panel
        title={<span className="flex items-center gap-2">数据库 CDC 同步<span className="text-[12.5px] font-semibold text-muted-foreground tabular-nums">{ov.cdc.length} 条</span></span>}
        aside={admin && (
          <Button size="sm" className="rounded-lg font-bold" onClick={() => setAdding((v) => !v)}>
            <PlusIcon />{adding ? '收起' : '新增同步'}
          </Button>
        )}
      >
        <div className="grid gap-4">
          {adding && admin && (
            <form
              className="grid gap-3 rounded-xl border bg-surface/50 p-4"
              onSubmit={(e) => {
                e.preventDefault();
                const parsedTables = tablesText.split(/[,，\s]+/).map((s) => s.trim()).filter(Boolean);
                const payload: api.CDCInput = { ...form, ...(parsedTables.length ? { tables: parsedTables } : {}) };
                act('add', async () => {
                  await api.saveCDC(company, payload);
                  setAdding(false);
                  setTablesText('');
                  setForm({ name: '', driver: 'postgres', mode: 'realtime', dsn: '', schema: '', publication: '', slot: '', every_minutes: 5 });
                }, '已保存同步管道');
              }}
            >
              <div className="grid gap-2.5 sm:grid-cols-4">
                <label className="grid gap-1 text-[12px] font-bold">名称
                  <Input value={form.name} onChange={(e) => setForm((x) => ({ ...x, name: e.target.value }))} placeholder="ERP 业务库" className="h-9 rounded-lg" />
                </label>
                <label className="grid gap-1 text-[12px] font-bold">数据库
                  <Select value={form.driver} onValueChange={(v) => {
                    const d = v as api.CDCInput['driver'];
                    setForm((x) => ({ ...x, driver: d, mode: d === 'sqlite' ? 'poll' : x.mode }));
                  }}>
                    <SelectTrigger className="h-9 w-full rounded-lg"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      <SelectItem value="postgres">PostgreSQL</SelectItem>
                      <SelectItem value="mysql">MySQL</SelectItem>
                      <SelectItem value="sqlite">SQLite</SelectItem>
                    </SelectContent>
                  </Select>
                </label>
                <label className="grid gap-1 text-[12px] font-bold">模式
                  <Select value={form.mode} onValueChange={(v) => setForm((x) => ({ ...x, mode: v as api.CDCInput['mode'] }))}>
                    <SelectTrigger className="h-9 w-full rounded-lg"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      {form.driver !== 'sqlite' && <SelectItem value="realtime">实时 CDC</SelectItem>}
                      <SelectItem value="poll">定时增量</SelectItem>
                    </SelectContent>
                  </Select>
                </label>
                {form.mode === 'poll' ? (
                  <label className="grid gap-1 text-[12px] font-bold">间隔（分钟）
                    <Input type="number" min={1} max={10080} value={form.every_minutes ?? 5}
                      onChange={(e) => setForm((x) => ({ ...x, every_minutes: Number(e.target.value) || 5 }))} className="h-9 rounded-lg tabular-nums" />
                  </label>
                ) : (
                  <label className="grid gap-1 text-[12px] font-bold">Schema
                    <Input value={form.schema ?? ''} onChange={(e) => setForm((x) => ({ ...x, schema: e.target.value }))} placeholder="public" className="h-9 rounded-lg font-mono" />
                  </label>
                )}
              </div>
              <div className="grid gap-2.5 sm:grid-cols-3">
                <label className="grid gap-1 text-[12px] font-bold sm:col-span-2">连接串
                  <Input type="password" autoComplete="off" value={form.dsn ?? ''} onChange={(e) => setForm((x) => ({ ...x, dsn: e.target.value }))}
                    placeholder={form.driver === 'sqlite' ? '/path/to/erp.db' : form.driver === 'mysql' ? 'user:pass@tcp(host:3306)/db' : 'postgres://user:pass@host:5432/db'}
                    className="h-9 rounded-lg font-mono" />
                </label>
                {form.mode === 'poll' && (
                  <label className="grid gap-1 text-[12px] font-bold">Schema
                    <Input value={form.schema ?? ''} onChange={(e) => setForm((x) => ({ ...x, schema: e.target.value }))} placeholder={form.driver === 'postgres' ? 'public' : ''} className="h-9 rounded-lg font-mono" />
                  </label>
                )}
              </div>
              <label className="grid gap-1 text-[12px] font-bold">同步表（逗号分隔，留空全部）
                <Input value={tablesText} onChange={(e) => setTablesText(e.target.value)} placeholder="orders, work_orders" className="h-9 rounded-lg font-mono" />
              </label>
              {form.driver === 'postgres' && form.mode === 'realtime' && (
                <div className="grid gap-2.5 sm:grid-cols-2">
                  <label className="grid gap-1 text-[12px] font-bold">Publication
                    <Input value={form.publication ?? ''} onChange={(e) => setForm((x) => ({ ...x, publication: e.target.value }))} placeholder="sf_pub" className="h-9 rounded-lg font-mono" />
                  </label>
                  <label className="grid gap-1 text-[12px] font-bold">Replication Slot
                    <Input value={form.slot ?? ''} onChange={(e) => setForm((x) => ({ ...x, slot: e.target.value }))} placeholder="sf_slot" className="h-9 rounded-lg font-mono" />
                  </label>
                </div>
              )}
              <div className="flex justify-end gap-2">
                <Button type="button" variant="ghost" size="sm" onClick={() => setAdding(false)}>取消</Button>
                <Button type="submit" size="sm" className="rounded-lg font-bold" disabled={busy === 'add' || !form.name.trim() || !form.dsn?.trim()}>
                  {busy === 'add' ? <LoaderCircleIcon className="animate-spin" /> : <DatabaseIcon />}保存
                </Button>
              </div>
            </form>
          )}

          {!ov.cdc.length && !adding && <p className="text-[13px] text-muted-foreground">暂无 CDC 同步管道</p>}

          {ov.cdc.length > 0 && (
            <ul className="grid gap-3">
              {ov.cdc.map((p) => {
                const badge = p.running
                  ? { label: '实时运行中', cls: 'bg-success-soft text-success' }
                  : p.enabled
                    ? { label: p.mode === 'poll' ? `每 ${p.every_minutes} 分钟` : '已启用', cls: 'bg-brand-soft text-primary' }
                    : !p.plan
                      ? { label: '未读表结构', cls: 'bg-surface text-muted-foreground' }
                      : !p.signed
                        ? { label: '待签字', cls: 'bg-warning-soft text-warning' }
                        : { label: '已停止', cls: 'bg-surface text-muted-foreground' };
                const cols = p.plan?.columns ?? [];
                return (
                  <li key={p.id} className="grid gap-2.5 rounded-xl border p-3.5 text-[13px]">
                    <div className="flex flex-wrap items-center gap-2">
                      <b className="text-[14px]">{p.name}</b>
                      <span className="rounded-md bg-surface px-1.5 py-px font-mono text-[11.5px] font-bold text-muted-foreground">{p.driver} · {p.mode === 'realtime' ? '实时' : '定时'}</span>
                      <span className={cn('rounded-md px-1.5 py-px text-[11px] font-bold', badge.cls)}>{badge.label}</span>
                      <span className="text-[12px] text-muted-foreground tabular-nums">已同步 {p.events_total} 条 · 最近 {fmtTime(p.last_sync_at)}</span>
                      <div className="ml-auto flex flex-wrap items-center gap-1">
                        {admin && (
                          <Button size="sm" variant="outline" className="h-7 rounded-lg px-2 text-[12px]" disabled={busy !== null}
                            onClick={() => act(`intro:${p.id}`, () => api.introspectCDC(company, p.id), '已读取表结构并生成脱敏草稿')}>
                            <RefreshCwIcon className={cn('size-3.5', busy === `intro:${p.id}` && 'animate-spin')} />读表结构
                          </Button>
                        )}
                        {cols.length > 0 && (
                          <Button size="sm" variant="outline" className="h-7 rounded-lg px-2 text-[12px]" onClick={() => setOpenPlan(openPlan === p.id ? null : p.id)}>
                            {openPlan === p.id ? '收起脱敏' : `脱敏计划 (${cols.length})`}
                          </Button>
                        )}
                        {admin && p.plan && !p.signed && (
                          <Button size="sm" className="h-7 rounded-lg px-2 text-[12px] font-bold" disabled={busy !== null}
                            onClick={() => act(`sign:${p.id}`, () => api.signCDCPlan(company, p.id), '已签字生效')}>
                            <PenLineIcon className="size-3.5" />签字
                          </Button>
                        )}
                        {p.signed && (
                          <Button size="sm" variant="outline" className="h-7 rounded-lg px-2 text-[12px]" disabled={busy !== null}
                            onClick={() => act(`sync:${p.id}`, () => api.syncCDC(company, p.id), '增量同步完成')}>
                            <PlayIcon className="size-3.5" />同步一次
                          </Button>
                        )}
                        {admin && p.signed && (
                          p.enabled || p.running ? (
                            <Button size="sm" variant="outline" className="h-7 rounded-lg px-2 text-[12px]" disabled={busy !== null}
                              onClick={() => act(`stop:${p.id}`, () => api.stopCDC(company, p.id), '已停止')}>
                              <SquareIcon className="size-3.5" />停止
                            </Button>
                          ) : (
                            <Button size="sm" className="h-7 rounded-lg px-2 text-[12px] font-bold" disabled={busy !== null}
                              onClick={() => act(`start:${p.id}`, () => api.startCDC(company, p.id), '已启动')}>
                              <ZapIcon className="size-3.5" />启动
                            </Button>
                          )
                        )}
                        {admin && (
                          <Button size="icon" variant="ghost" className="size-7 rounded-lg text-muted-foreground hover:bg-danger-soft hover:text-destructive" title="删除"
                            onClick={() => act(`del:${p.id}`, () => api.deleteCDC(company, p.id), '已删除')}>
                            <Trash2Icon className="size-3.5" />
                          </Button>
                        )}
                      </div>
                    </div>
                    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 font-mono text-[11.5px] text-muted-foreground">
                      <span className="truncate">{p.source}</span>
                      {p.tables && p.tables.length > 0 && <span>表 {p.tables.join(', ')}</span>}
                      {p.checkpoint?.Position && <span>位点 {p.checkpoint.Position}</span>}
                      {p.checkpoint?.Cursor && <span className="truncate">游标 {p.checkpoint.Cursor}</span>}
                    </div>
                    {p.last_error && <p className="rounded-lg bg-danger-soft px-2.5 py-1.5 text-[12px] text-destructive">{p.last_error}</p>}

                    {openPlan === p.id && cols.length > 0 && (
                      <div className="rounded-lg border bg-surface/40 p-2">
                        <Table>
                          <TableHeader>
                            <TableRow className="text-[11.5px]">
                              <TableHead>表</TableHead><TableHead>列</TableHead><TableHead>敏感类型</TableHead><TableHead>处理</TableHead>
                            </TableRow>
                          </TableHeader>
                          <TableBody>
                            {cols.map((c) => (
                              <Fragment key={`${c.table}.${c.column}`}>
                                <TableRow className="text-[12.5px]">
                                  <TableCell className="font-mono">{c.table}</TableCell>
                                  <TableCell className="font-mono font-bold">{c.column}</TableCell>
                                  <TableCell className="text-muted-foreground">{c.pii_kind || '—'}</TableCell>
                                  <TableCell>
                                    {admin ? (
                                      <Select value={c.action} onValueChange={(v) => act(`amend:${p.id}:${c.table}.${c.column}`, () => api.amendCDCPlan(company, p.id, [{ table: c.table, column: c.column, action: v as api.CDCMaskAction }]))}>
                                        <SelectTrigger className="h-7 w-28 rounded-md text-[12px]"><SelectValue /></SelectTrigger>
                                        <SelectContent>{MASK_ACTIONS.map((a) => <SelectItem key={a} value={a}>{MASK_LABEL[a]}</SelectItem>)}</SelectContent>
                                      </Select>
                                    ) : MASK_LABEL[c.action] ?? c.action}
                                  </TableCell>
                                </TableRow>
                              </Fragment>
                            ))}
                          </TableBody>
                        </Table>
                      </div>
                    )}
                  </li>
                );
              })}
            </ul>
          )}
        </div>
      </Panel>

      <Panel
        title={<span className="flex items-center gap-2">已同步表 SQL 查询{tables && <span className="text-[12.5px] font-semibold text-muted-foreground tabular-nums">{tables.length} 张表</span>}</span>}
        aside={
          <Button size="sm" variant="outline" className="rounded-lg font-bold" disabled={busy !== null} onClick={loadTables}>
            <RefreshCwIcon className={cn('size-3.5', busy === 'tables' && 'animate-spin')} />加载表清单
          </Button>
        }
      >
        <div className="grid gap-3">
          {tables && tables.length === 0 && <p className="text-[13px] text-muted-foreground">暂无已同步表</p>}
          {tables && tables.length > 0 && (
            <div className="flex flex-wrap gap-1.5">
              {tables.map((t) => (
                <button
                  key={t.name}
                  type="button"
                  onClick={() => setSqlText(`SELECT * FROM ${t.name} LIMIT 20`)}
                  className="inline-flex items-center gap-1.5 rounded-lg border bg-surface px-2.5 py-1 font-mono text-[12px] font-bold hover:border-primary hover:bg-brand-soft hover:text-primary"
                >
                  <Table2Icon className="size-3.5 text-muted-foreground" />
                  <span>{t.name}</span>
                  {t.row_count !== undefined && <span className="text-[11px] font-normal text-muted-foreground tabular-nums">{t.row_count}</span>}
                </button>
              ))}
            </div>
          )}

          <div className="grid gap-2">
            <Textarea
              value={sqlText}
              onChange={(e) => setSqlText(e.target.value)}
              placeholder="SELECT * FROM ... LIMIT 20"
              rows={3}
              className="rounded-xl font-mono text-[12.5px]"
              aria-label="SQL 查询"
            />
            <div className="flex items-center justify-between gap-2">
              {sqlResult ? (
                <span className="text-[12px] text-muted-foreground tabular-nums">
                  返回 {sqlResult.count ?? sqlResult.rows.length} 行
                </span>
              ) : <span />}
              <Button size="sm" className="rounded-lg font-bold" disabled={busy !== null || !sqlText.trim()} onClick={runSQL}>
                {busy === 'sql' ? <LoaderCircleIcon className="animate-spin" /> : <PlayIcon />}查询
              </Button>
            </div>
          </div>

          {sqlError && <p className="rounded-lg bg-danger-soft px-2.5 py-1.5 text-[12px] text-destructive">{sqlError}</p>}

          {sqlResult && sqlCols.length > 0 && (
            <div className="overflow-x-auto rounded-xl border">
              <Table>
                <TableHeader>
                  <TableRow className="text-[11.5px]">
                    {sqlCols.map((col) => <TableHead key={col} className="font-mono whitespace-nowrap">{col}</TableHead>)}
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {sqlResult.rows.length === 0 ? (
                    <TableRow><TableCell colSpan={sqlCols.length} className="text-center text-[12.5px] text-muted-foreground">空结果</TableCell></TableRow>
                  ) : sqlResult.rows.map((row, rIdx) => (
                    <TableRow key={rIdx} className="text-[12px]">
                      {sqlCols.map((col, cIdx) => (
                        <TableCell key={col} className="max-w-[260px] truncate font-mono">
                          {fmtCell(Array.isArray(row) ? row[cIdx] : (row as Record<string, unknown>)[col])}
                        </TableCell>
                      ))}
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
        </div>
      </Panel>

      <Panel
        title="时序自动化（定时汇总 · 实时触发）"
        aside={
          <div className="flex items-center gap-2">
            <Button size="sm" variant="outline" className="rounded-lg font-bold" disabled={busy !== null}
              onClick={() => act('digest', () => api.runSeriesDigest(company), '时序汇总已生成')}>
              {busy === 'digest' ? <LoaderCircleIcon className="animate-spin" /> : <ActivityIcon />}立即汇总
            </Button>
            {admin && (
              <Button size="sm" className="rounded-lg font-bold" disabled={busy !== null}
                onClick={() => act('pol', () => api.saveSeriesPolicy(company, pol), '已保存时序策略')}>
                保存策略
              </Button>
            )}
          </div>
        }
      >
        <div className="grid gap-4">
          <div className="grid gap-4 md:grid-cols-2">
            <div className="grid gap-2.5 rounded-xl border p-3.5 text-[13px]">
              <div className="flex items-center justify-between">
                <b>定时汇总</b>
                <Toggle checked={pol.digest.enabled} disabled={!admin} onChange={(v) => setPol((x) => x && ({ ...x, digest: { ...x.digest, enabled: v } }))} />
              </div>
              <div className="grid grid-cols-2 gap-2">
                <label className="grid gap-1 text-[12px] text-muted-foreground">间隔（分钟）
                  <Input type="number" min={5} max={10080} disabled={!admin} value={pol.digest.every_minutes}
                    onChange={(e) => setPol((x) => x && ({ ...x, digest: { ...x.digest, every_minutes: Number(e.target.value) || 60 } }))} className="h-8 rounded-lg tabular-nums" />
                </label>
                <label className="grid gap-1 text-[12px] text-muted-foreground">窗口（小时）
                  <Input type="number" min={1} max={720} disabled={!admin} value={pol.digest.window_hours}
                    onChange={(e) => setPol((x) => x && ({ ...x, digest: { ...x.digest, window_hours: Number(e.target.value) || 1 } }))} className="h-8 rounded-lg tabular-nums" />
                </label>
              </div>
              <label className="flex items-center justify-between text-[12.5px]">
                <span>写入知识库</span>
                <Toggle checked={pol.digest.write_to_kb} disabled={!admin} onChange={(v) => setPol((x) => x && ({ ...x, digest: { ...x.digest, write_to_kb: v } }))} />
              </label>
            </div>

            <div className="grid gap-2.5 rounded-xl border p-3.5 text-[13px]">
              <div className="flex items-center justify-between">
                <b>实时事件触发</b>
                <Toggle checked={pol.trigger.enabled} disabled={!admin} onChange={(v) => setPol((x) => x && ({ ...x, trigger: { ...x.trigger, enabled: v } }))} />
              </div>
              <div className="grid gap-2 text-[12.5px]">
                <label className="flex items-center justify-between"><span>读数异常触发</span>
                  <Toggle checked={pol.trigger.on_anomaly} disabled={!admin} onChange={(v) => setPol((x) => x && ({ ...x, trigger: { ...x.trigger, on_anomaly: v } }))} />
                </label>
                <label className="flex items-center justify-between"><span>本体约束超限触发</span>
                  <Toggle checked={pol.trigger.on_violation} disabled={!admin} onChange={(v) => setPol((x) => x && ({ ...x, trigger: { ...x.trigger, on_violation: v } }))} />
                </label>
                <label className="flex items-center justify-between"><span>自动运行 factory_triage 研判</span>
                  <Toggle checked={pol.trigger.auto_triage} disabled={!admin} onChange={(v) => setPol((x) => x && ({ ...x, trigger: { ...x.trigger, auto_triage: v } }))} />
                </label>
                <label className="flex items-center justify-between gap-2">
                  <span className="text-muted-foreground">单设备冷却（分钟）</span>
                  <Input type="number" min={1} max={1440} disabled={!admin} value={pol.trigger.cooldown_minutes}
                    onChange={(e) => setPol((x) => x && ({ ...x, trigger: { ...x.trigger, cooldown_minutes: Number(e.target.value) || 30 } }))} className="h-8 w-24 rounded-lg tabular-nums" />
                </label>
              </div>
            </div>
          </div>

          {ov.series_runs.length > 0 && (
            <div className="grid gap-1.5">
              <span className="text-[12px] font-bold text-muted-foreground">最近汇总</span>
              <ul className="grid gap-1.5">
                {ov.series_runs.slice(0, 5).map((r) => (
                  <li key={r.id} className="flex flex-wrap items-center gap-x-3 gap-y-0.5 rounded-lg bg-surface/60 px-3 py-2 text-[12.5px]">
                    <span className="text-muted-foreground tabular-nums">{fmtTime(r.at)}</span>
                    <span className="font-semibold">{r.summary}</span>
                    {r.knowledge_id && <span className="ml-auto rounded bg-brand-soft px-1.5 py-px font-mono text-[11px] font-bold text-primary">已入知识库</span>}
                  </li>
                ))}
              </ul>
            </div>
          )}

          {ov.events.length > 0 && (
            <div className="grid gap-1.5">
              <span className="text-[12px] font-bold text-muted-foreground">实时触发记录</span>
              <ul className="grid gap-1.5">
                {ov.events.slice(0, 8).map((ev) => (
                  <li key={ev.id} className="flex flex-wrap items-center gap-x-2.5 gap-y-0.5 rounded-lg border px-3 py-2 text-[12.5px]">
                    <span className="text-muted-foreground tabular-nums">{fmtTime(ev.at)}</span>
                    <span className={cn('rounded px-1.5 py-px text-[11px] font-bold', ev.kind === 'violation' ? 'bg-danger-soft text-destructive' : 'bg-warning-soft text-warning')}>
                      {ev.kind === 'violation' ? '约束超限' : '读数异常'}
                    </span>
                    <b className="font-mono">{ev.asset}</b>
                    <span className="truncate text-muted-foreground">{ev.symptom}</span>
                    <span className="ml-auto font-mono text-[11.5px] text-primary">{ev.workflow_id || ev.action}</span>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      </Panel>

      <Panel
        title={
          <span className="flex items-center gap-2">
            外发通知（Webhook）
            <span className="text-[12px] font-semibold text-muted-foreground tabular-nums">
              已发 {wh.sent_count} · 失败 {wh.failed_count}{wh.last_sent_at ? ` · 最近 ${fmtTime(wh.last_sent_at)}` : ''}
            </span>
          </span>
        }
        aside={admin && (
          <div className="flex items-center gap-2">
            <Button size="sm" variant="outline" className="rounded-lg font-bold" disabled={busy !== null || !wh.url.trim()}
              onClick={() => act('wh-test', () => api.testWebhook(company), '测试推送已发送')}>
              {busy === 'wh-test' ? <LoaderCircleIcon className="animate-spin" /> : <SendIcon />}测试推送
            </Button>
            <Button size="sm" className="rounded-lg font-bold" disabled={busy !== null}
              onClick={() => act('wh-save', async () => {
                await api.saveWebhook(company, {
                  enabled: wh.enabled,
                  url: wh.url.trim(),
                  format: wh.format,
                  ...(whSecret ? { secret: whSecret } : {}),
                  on_trigger: wh.on_trigger,
                  on_digest: wh.on_digest,
                  on_guard_pending: wh.on_guard_pending,
                });
                setWhSecret('');
              }, '已保存 Webhook 配置')}>
              {busy === 'wh-save' ? <LoaderCircleIcon className="animate-spin" /> : <BellIcon />}保存
            </Button>
          </div>
        )}
      >
        <div className="grid gap-3.5 text-[13px]">
          <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border px-3.5 py-2.5">
            <span className="font-bold">启用推送</span>
            <Toggle checked={wh.enabled} disabled={!admin} onChange={(v) => setWh((x) => ({ ...x, enabled: v }))} />
          </div>

          <div className="grid gap-2.5 sm:grid-cols-3">
            <label className="grid gap-1 text-[12px] font-bold">格式
              <Select value={wh.format} disabled={!admin} onValueChange={(v) => setWh((x) => ({ ...x, format: v as api.WebhookFormat }))}>
                <SelectTrigger className="h-9 w-full rounded-lg"><SelectValue /></SelectTrigger>
                <SelectContent>
                  {WEBHOOK_FORMATS.map((f) => <SelectItem key={f.value} value={f.value}>{f.label}</SelectItem>)}
                </SelectContent>
              </Select>
            </label>
            <label className="grid gap-1 text-[12px] font-bold sm:col-span-2">Webhook URL
              <Input value={wh.url} disabled={!admin} onChange={(e) => setWh((x) => ({ ...x, url: e.target.value }))}
                placeholder="https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=..." className="h-9 rounded-lg font-mono" />
            </label>
          </div>

          <label className="grid gap-1 text-[12px] font-bold">HMAC 密钥（可选）
            <Input type="password" autoComplete="off" value={whSecret} disabled={!admin} onChange={(e) => setWhSecret(e.target.value)}
              placeholder={wh.has_secret ? '已配置，留空保持不变' : '留空不签名'} className="h-9 rounded-lg font-mono" />
          </label>

          <div className="grid gap-2.5 sm:grid-cols-3">
            <label className="flex items-center justify-between rounded-xl border px-3 py-2 text-[12.5px]">
              <span>实时触发</span>
              <Toggle checked={wh.on_trigger} disabled={!admin} onChange={(v) => setWh((x) => ({ ...x, on_trigger: v }))} />
            </label>
            <label className="flex items-center justify-between rounded-xl border px-3 py-2 text-[12.5px]">
              <span>定时汇总</span>
              <Toggle checked={wh.on_digest} disabled={!admin} onChange={(v) => setWh((x) => ({ ...x, on_digest: v }))} />
            </label>
            <label className="flex items-center justify-between rounded-xl border px-3 py-2 text-[12.5px]">
              <span>指令待审批</span>
              <Toggle checked={wh.on_guard_pending} disabled={!admin} onChange={(v) => setWh((x) => ({ ...x, on_guard_pending: v }))} />
            </label>
          </div>

          {wh.last_error && <p className="rounded-lg bg-danger-soft px-2.5 py-1.5 text-[12px] text-destructive">{wh.last_error}</p>}
        </div>
      </Panel>
    </div>
  );
}
