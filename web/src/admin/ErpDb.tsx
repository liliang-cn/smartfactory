// ERP 数据库: the company's own database read into Athanor's brain for the assistants, through a
// plan an administrator reads and signs: which columns leave the database, which are masked.
import { Fragment, useCallback, useEffect, useMemo, useState } from 'react';
import { toast } from 'sonner';
import { CircleAlertIcon, DatabaseIcon, LoaderCircleIcon, PenLineIcon, PlayIcon, RefreshCwIcon, Trash2Icon } from 'lucide-react';
import {
  AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle,
} from '@/components/ui/alert-dialog';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { cn } from '@/lib/utils';
import * as api from './api';
import { Panel } from './Panel';

const ACTION: Record<api.ERPAction, { label: string; tone: string }> = {
  keep: { label: '原样', tone: 'text-foreground' },
  mask: { label: '部分遮盖', tone: 'text-warning' },
  hash: { label: '换成哈希', tone: 'text-warning' },
  generalize: { label: '取区间', tone: 'text-warning' },
  pseudonymize: { label: '换成代号', tone: 'text-warning' },
  redact: { label: '抹掉', tone: 'text-destructive' },
  drop: { label: '不读', tone: 'text-muted-foreground' },
};
const ACTIONS = Object.keys(ACTION) as api.ERPAction[];

const KIND: Record<string, string> = {
  name: '姓名', phone: '电话', email: '邮箱', id_card: '身份证号', address: '地址', ip: 'IP', bank_card: '银行卡',
  passport: '护照', birthday: '生日', age: '年龄', gender: '性别', plate: '车牌', credit_card: '信用卡',
};

const EVERY: [number, string][] = [[0, '只在点读取时'], [15, '每 15 分钟'], [60, '每小时'], [360, '每 6 小时'], [1440, '每天']];

const when = (iso?: string) => (iso ? new Date(iso).toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '');

function Connect({ company, again, onDone }: { company: string; again?: api.ERPStatus; onDone(s: api.ERPStatus): void }) {
  const [driver, setDriver] = useState<string>(again?.driver ?? 'postgres');
  const [dsn, setDsn] = useState('');
  const [schema, setSchema] = useState(again?.schema ?? '');
  const [busy, setBusy] = useState(false);
  const go = async () => {
    setBusy(true);
    try {
      onDone(await api.connectERP(company, driver, dsn, schema));
      setDsn('');
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <form className="grid gap-3 sm:grid-cols-[140px_minmax(0,1fr)_140px_auto] sm:items-end" onSubmit={(e) => { e.preventDefault(); go(); }}>
      <label className="grid gap-1.5 text-[12.5px] font-bold">数据库
        <Select value={driver} onValueChange={setDriver}>
          <SelectTrigger className="h-10 w-full rounded-lg"><SelectValue /></SelectTrigger>
          <SelectContent><SelectItem value="postgres">PostgreSQL</SelectItem><SelectItem value="mysql">MySQL</SelectItem></SelectContent>
        </Select>
      </label>
      <label className="grid gap-1.5 text-[12.5px] font-bold">连接串
        <Input type="password" autoComplete="off" className="h-10 rounded-lg font-mono" value={dsn} onChange={(e) => setDsn(e.target.value)}
          placeholder={again ? '不填就用现在的连接' : driver === 'mysql' ? '用户:密码@tcp(主机:3306)/库名' : 'postgres://用户:密码@主机:5432/库名'} />
      </label>
      <label className="grid gap-1.5 text-[12.5px] font-bold">Schema
        <Input className="h-10 rounded-lg font-mono" value={schema} onChange={(e) => setSchema(e.target.value)} placeholder={driver === 'mysql' ? '库名' : 'public'} />
      </label>
      <Button type="submit" className="h-10 rounded-lg font-bold" disabled={busy || (!again && !dsn.trim())}>
        {busy ? <LoaderCircleIcon className="animate-spin" /> : <DatabaseIcon />}读取表结构
      </Button>
    </form>
  );
}

function Runs({ runs }: { runs: api.ERPRun[] }) {
  return (
    <ul className="grid gap-1.5">
      {runs.map((r) => (
        <li key={r.id} className="grid gap-0.5 text-[12.5px]">
          <div className="flex flex-wrap items-center gap-x-3">
            <b className="w-24 tabular-nums">{when(r.ended)}</b>
            <span className="tabular-nums">{r.rows} 行</span>
            <span className="tabular-nums text-muted-foreground">{r.facts} 条事实{r.retracted ? `，撤回 ${r.retracted} 条旧的` : ''}</span>
            {r.dryRun && <span className="rounded-md bg-surface px-1.5 text-[11px] font-bold text-muted-foreground">试读</span>}
          </div>
          {!!r.drift?.length && <p className="pl-[108px] text-warning max-sm:pl-0">计划里没有、没读的列：{r.drift.join('、')}</p>}
          {!!r.gone?.length && <p className="pl-[108px] text-warning max-sm:pl-0">库里已经没有的列：{r.gone.join('、')}</p>}
          {r.errors?.slice(0, 3).map((e) => <p key={e} className="pl-[108px] text-destructive max-sm:pl-0">{e}</p>)}
        </li>
      ))}
    </ul>
  );
}

export function ErpDb({ company }: { company: string }) {
  const [st, setSt] = useState<api.ERPStatus | null>(null);
  const [error, setError] = useState<string>();
  const [again, setAgain] = useState(false);
  const [signing, setSigning] = useState(false);
  const [leaving, setLeaving] = useState(false);
  const [running, setRunning] = useState(false);
  const [saving, setSaving] = useState<string | null>(null);
  const [showCols, setShowCols] = useState(false);
  const load = useCallback(() => {
    api.erpdb(company).then((s) => { setSt(s); setError(undefined); }, (e: Error) => setError(e.message));
  }, [company]);
  useEffect(load, [load]);

  const plan = st?.plan;
  const draft = plan?.state === 'draft';
  const tables = useMemo(() => {
    const out = new Map<string, api.ERPColumn[]>();
    for (const c of plan?.columns ?? []) out.set(c.table, [...(out.get(c.table) ?? []), c]);
    return [...out];
  }, [plan]);
  const counts = useMemo(() => {
    const cs = plan?.columns ?? [];
    return { all: cs.length, kept: cs.filter((c) => c.action === 'keep').length, masked: cs.filter((c) => c.action !== 'keep' && c.action !== 'drop').length, dropped: cs.filter((c) => c.action === 'drop').length };
  }, [plan]);

  const amend = async (c: api.ERPColumn, action: api.ERPAction) => {
    setSaving(`${c.table}.${c.column}`);
    try {
      setSt(await api.amendERP(company, [{ table: c.table, column: c.column, action }]));
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setSaving(null);
    }
  };
  const run = async () => {
    setRunning(true);
    try {
      const r = await api.runERP(company);
      toast.success(`读了 ${r.rows} 行，${r.facts} 条事实`);
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setRunning(false);
      load();
    }
  };

  if (error) return <Panel title="ERP 数据库"><p className="text-[13px] text-destructive">{error}</p></Panel>;
  if (!st) return <Panel title="ERP 数据库"><div className="h-12" /></Panel>;

  return (
    <Panel
      title={<span className="flex items-center gap-2">ERP 数据库{plan && <span className="truncate font-mono text-[12.5px] font-semibold text-muted-foreground">{plan.source}</span>}</span>}
      aside={st.connected && (
        <>
          {st.signed && (
            <Button size="sm" className="rounded-lg font-bold" disabled={running} onClick={run}>
              {running ? <LoaderCircleIcon className="animate-spin" /> : <PlayIcon />}立即读取
            </Button>
          )}
          <Button size="sm" variant="outline" className="rounded-lg font-bold" onClick={() => setAgain((a) => !a)}><RefreshCwIcon />重读表结构</Button>
          <Button variant="ghost" size="icon" className="size-8 rounded-lg text-muted-foreground hover:bg-danger-soft hover:text-destructive" title="断开" aria-label="断开 ERP 数据库"
            onClick={() => setLeaving(true)}><Trash2Icon /></Button>
        </>
      )}
    >
      <div className="grid gap-4">
        {(!st.connected || again) && <Connect company={company} again={st.connected ? st : undefined} onDone={(s) => { setSt(s); setAgain(false); }} />}

        {st.lastError && <p className="flex items-center gap-1.5 text-[12.5px] text-destructive"><CircleAlertIcon className="size-4 shrink-0" />{st.lastError}</p>}

        {plan && (
          <>
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[12.5px]">
              <span className={cn('rounded-md px-1.5 py-px text-[11px] font-bold', draft ? 'bg-warning-soft text-warning' : 'bg-success-soft text-success')}>
                {draft ? '草稿，未签字' : plan.state === 'signed' ? '已签字生效' : '已被新计划替换'}
              </span>
              {plan.signedBy && <span className="text-muted-foreground">{plan.signedBy}，{when(plan.signedAt)}</span>}
              <span className="text-muted-foreground tabular-nums">{counts.all} 列：原样 {counts.kept}，脱敏 {counts.masked}，不读 {counts.dropped}</span>
              {draft && st.signed && <span className="text-muted-foreground">在用的还是上一份签过的计划</span>}
              {draft && <Button size="sm" className="ml-auto rounded-lg font-bold" onClick={() => setSigning(true)}><PenLineIcon />签字生效</Button>}
            </div>

            {st.signed && (
              <div className="grid gap-2">
                <div className="flex flex-wrap items-center gap-2 text-[13px]">
                  <b>读取</b>
                  <Select value={String(st.every ?? 0)} onValueChange={async (v) => {
                    try { setSt(await api.everyERP(company, Number(v))); } catch (e) { toast.error((e as Error).message); }
                  }}>
                    <SelectTrigger className="h-8 w-40 rounded-lg text-[12.5px]"><SelectValue /></SelectTrigger>
                    <SelectContent>{EVERY.map(([m, l]) => <SelectItem key={m} value={String(m)}>{l}</SelectItem>)}</SelectContent>
                  </Select>
                </div>
                {st.runs?.length ? <Runs runs={st.runs} /> : <p className="text-[12.5px] text-muted-foreground">还没读过</p>}
              </div>
            )}
            {!draft && (
              <button type="button" className="justify-self-start text-[12.5px] font-bold text-muted-foreground hover:text-foreground" onClick={() => setShowCols((v) => !v)}>
                {showCols ? '收起计划' : `看计划的 ${counts.all} 列`}
              </button>
            )}
            {(draft || showCols) && (
            <Table>
              <TableHeader>
                <TableRow className="text-[12px]">
                  <TableHead>列</TableHead><TableHead className="max-sm:hidden">类型</TableHead><TableHead>识别为</TableHead>
                  <TableHead className="w-40">处理</TableHead><TableHead className="max-md:hidden">进库后</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {tables.map(([table, cols]) => (
                  <Fragment key={table}>
                    <TableRow className="hover:bg-transparent"><TableCell colSpan={5} className="bg-surface/60 py-1.5 font-mono text-[12.5px] font-bold">{table}</TableCell></TableRow>
                    {cols.map((c) => {
                      const key = `${c.table}.${c.column}`;
                      return (
                        <TableRow key={key} className="text-[13px]">
                          <TableCell className="font-mono">{c.column}</TableCell>
                          <TableCell className="font-mono text-[12px] text-muted-foreground max-sm:hidden">{c.type}</TableCell>
                          <TableCell>{c.kind ? <span className="rounded-md bg-warning-soft px-1.5 py-px text-[11px] font-bold text-warning">{KIND[c.kind] ?? c.kind}</span> : null}</TableCell>
                          <TableCell>
                            {draft ? (
                              <Select value={c.action} onValueChange={(v) => amend(c, v as api.ERPAction)} disabled={saving === key}>
                                <SelectTrigger className={cn('h-8 w-full rounded-lg text-[12.5px] font-bold', ACTION[c.action].tone)}><SelectValue /></SelectTrigger>
                                <SelectContent>{ACTIONS.map((a) => <SelectItem key={a} value={a}>{ACTION[a].label}</SelectItem>)}</SelectContent>
                              </Select>
                            ) : <b className={cn('text-[12.5px]', ACTION[c.action].tone)}>{ACTION[c.action].label}</b>}
                            {c.by && c.reason && !c.reason.startsWith('rule') && <div className="truncate text-[11.5px] text-muted-foreground" title={c.reason}>{c.by}：{c.reason}</div>}
                          </TableCell>
                          <TableCell className="max-w-[220px] truncate font-mono text-[12px] text-muted-foreground max-md:hidden" title={c.action === 'keep' && c.kind ? undefined : c.enters}>{c.action === 'drop' ? '' : c.action === 'keep' && c.kind ? <span className="font-sans opacity-70">原值</span> : c.enters}</TableCell>
                        </TableRow>
                      );
                    })}
                  </Fragment>
                ))}
              </TableBody>
            </Table>
            )}
          </>
        )}

      </div>

      <AlertDialog open={signing} onOpenChange={setSigning}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>按这份计划读取 ERP 数据库？</AlertDialogTitle>
            <AlertDialogDescription>
              {counts.all} 列里原样读 {counts.kept} 列，脱敏 {counts.masked} 列，{counts.dropped} 列不读。签字人记为你，签完马上读一次。
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>再看看</AlertDialogCancel>
            <AlertDialogAction onClick={async () => {
              try {
                const s = await api.signERP(company, plan!.hash);
                setSt(s);
                const r = s.runs?.[0];
                toast.success(r ? `已生效，读了 ${r.rows} 行` : '已生效');
              } catch (e) {
                toast.error((e as Error).message);
                load();
              }
            }}>签字</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={leaving} onOpenChange={setLeaving}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>断开 ERP 数据库？</AlertDialogTitle>
            <AlertDialogDescription>连接串从这台服务器删掉，助手不再查 ERP 里的记录。</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>不断开</AlertDialogCancel>
            <AlertDialogAction className="bg-destructive text-white hover:bg-destructive/90" onClick={async () => {
              try { await api.disconnectERP(company); load(); } catch (e) { toast.error((e as Error).message); }
            }}>断开</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Panel>
  );
}
