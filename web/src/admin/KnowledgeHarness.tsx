import { useCallback, useEffect, useState } from 'react';
import { toast } from 'sonner';
import {
  ActivityIcon, AlertTriangleIcon, ArrowRightIcon, CheckCircle2Icon, DownloadIcon, GitForkIcon,
  LoaderCircleIcon, PlayIcon, PlusIcon, RefreshCwIcon, RouteIcon, SearchIcon, ShieldAlertIcon, SparklesIcon,
} from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Textarea } from '@/components/ui/textarea';
import { cn } from '@/lib/utils';
import * as api from './api';
import { Panel } from './Panel';

const OUTCOME_TONE: Record<string, { label: string; cls: string }> = {
  success: { label: '成功', cls: 'bg-success-soft text-success' },
  partial: { label: '部分', cls: 'bg-warning-soft text-warning' },
  failure: { label: '失败', cls: 'bg-danger-soft text-destructive' },
};

const WF_STATUS: Record<string, { label: string; cls: string }> = {
  done: { label: '完成', cls: 'bg-success-soft text-success' },
  completed: { label: '完成', cls: 'bg-success-soft text-success' },
  running: { label: '运行中', cls: 'bg-brand-soft text-primary' },
  pending: { label: '等待', cls: 'bg-surface text-muted-foreground' },
  failed: { label: '失败', cls: 'bg-danger-soft text-destructive' },
  cancelled: { label: '已取消', cls: 'bg-surface text-muted-foreground' },
};

const fmtTime = (iso?: string) => (iso ? new Date(iso).toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '—');
const fmtUSD = (v: number) => (v === 0 ? '$0' : v < 0.01 ? `$${v.toFixed(4)}` : `$${v.toFixed(2)}`);

/** Flow-scored multi-hop path tracer inside the Knowledge graph sidebar. */
export function PathTrace({ company, seed, onPick }: { company: string; seed?: string | null; onPick(name: string): void }) {
  const [input, setInput] = useState(seed ?? '');
  const [depth, setDepth] = useState('4');
  const [busy, setBusy] = useState(false);
  const [res, setRes] = useState<api.SearchPathsResponse | null>(null);

  useEffect(() => {
    if (!seed) return;
    setInput((cur) => {
      const parts = cur.split(/[,，]/).map((s) => s.trim()).filter(Boolean);
      if (parts.includes(seed)) return cur;
      return parts.length === 0 ? seed : `${parts.join('，')}，${seed}`;
    });
  }, [seed]);

  const run = async () => {
    const names = input.split(/[,，\n]/).map((s) => s.trim()).filter(Boolean);
    if (!names.length || busy) return;
    setBusy(true);
    try {
      setRes(await api.knowledgePaths(company, names, Number(depth) || 4, 12));
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="grid gap-3">
      <form className="grid gap-2" onSubmit={(e) => { e.preventDefault(); run(); }}>
        <div className="flex gap-1.5">
          <Input value={input} onChange={(e) => setInput(e.target.value)} placeholder="实体名（逗号分隔），如 IH-101，远岳动力" className="h-9 flex-1 rounded-xl text-[13px]" aria-label="路径实体" />
          <Select value={depth} onValueChange={setDepth}>
            <SelectTrigger className="h-9 w-[74px] rounded-xl text-[12.5px]" aria-label="跳数"><SelectValue /></SelectTrigger>
            <SelectContent>
              {['2', '3', '4', '5', '6'].map((d) => <SelectItem key={d} value={d}>{d} 跳</SelectItem>)}
            </SelectContent>
          </Select>
          <Button type="submit" size="sm" className="h-9 rounded-xl font-bold" disabled={!input.trim() || busy}>
            {busy ? <LoaderCircleIcon className="animate-spin" /> : <RouteIcon />}查
          </Button>
        </div>
      </form>
      {res && (
        <div className="grid gap-2">
          {!!res.unresolved?.length && (
            <p className="text-[12px] text-warning">未识别：{res.unresolved.join('、')}</p>
          )}
          <p className="text-[12px] text-muted-foreground tabular-nums">
            {res.paths.length} 条路径 · 扩展 {res.expansions} 次{res.truncated ? '（已截断）' : ''}
          </p>
          <ol className="grid gap-2">
            {res.paths.map((p, i) => {
              const from = p.from.replace(/^entity:/, '');
              const to = p.to.replace(/^entity:/, '');
              return (
              <li key={i} className="grid gap-1.5 rounded-xl border p-2.5 text-[12.5px]">
                <div className="flex flex-wrap items-center gap-1.5">
                  <button type="button" onClick={() => onPick(from)} className="rounded-md bg-surface px-1.5 py-px font-bold hover:bg-brand-soft hover:text-primary">{from}</button>
                  <ArrowRightIcon className="size-3.5 text-muted-foreground" />
                  <button type="button" onClick={() => onPick(to)} className="rounded-md bg-surface px-1.5 py-px font-bold hover:bg-brand-soft hover:text-primary">{to}</button>
                  <span className="ml-auto text-[11.5px] text-muted-foreground tabular-nums">{p.hops} 跳 · {p.score.toFixed(3)}</span>
                </div>
                <p className="leading-relaxed text-muted-foreground">{p.sentence}</p>
              </li>
              );
            })}
          </ol>
          {!res.paths.length && <p className="py-3 text-center text-[12.5px] text-muted-foreground">没有找到连通路径</p>}
        </div>
      )}
    </div>
  );
}

/** Operational Experience Memory view: recall + save curated floor lessons. */
export function ExperiencesView({ company }: { company: string }) {
  const [q, setQ] = useState('');
  const [taskType, setTaskType] = useState('');
  const [items, setItems] = useState<api.AgentExperience[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [adding, setAdding] = useState(false);
  const [form, setForm] = useState({ task_type: 'anomaly_triage', outcome: 'success', action_taken: '', context_summary: '', lesson: '' });

  const load = useCallback(async (query = q, tt = taskType) => {
    setBusy(true);
    try {
      const res = await api.knowledgeExperiences(company, query, tt, 30);
      setItems(res.experiences ?? []);
    } catch (e) {
      toast.error((e as Error).message);
      setItems([]);
    } finally {
      setBusy(false);
    }
  }, [company, q, taskType]);

  useEffect(() => { load('', ''); }, [company]); // eslint-disable-line react-hooks/exhaustive-deps

  const save = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!form.lesson.trim()) return;
    setBusy(true);
    try {
      await api.saveKnowledgeExperience(company, {
        task_type: form.task_type.trim() || 'general',
        action_taken: form.action_taken.trim() || 'manual',
        context_summary: form.context_summary.trim() || undefined,
        outcome: form.outcome,
        lesson: form.lesson.trim(),
        confidence: 0.9,
        provenance: 'curated',
      });
      toast.success('经验已保存');
      setForm({ task_type: 'anomaly_triage', outcome: 'success', action_taken: '', context_summary: '', lesson: '' });
      setAdding(false);
      await load(q, taskType);
    } catch (err) {
      toast.error((err as Error).message);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Panel
      title={<span className="flex items-center gap-2">经验库{items && <span className="text-[12.5px] font-semibold text-muted-foreground tabular-nums">{items.length} 条</span>}</span>}
      aside={
        <Button size="sm" className="rounded-lg font-bold" onClick={() => setAdding((v) => !v)}>
          <PlusIcon />{adding ? '收起' : '记一条'}
        </Button>
      }
    >
      <div className="grid gap-4">
        <form className="flex flex-wrap gap-2" onSubmit={(e) => { e.preventDefault(); load(); }}>
          <div className="relative min-w-[200px] flex-1">
            <Input value={q} onChange={(e) => setQ(e.target.value)} placeholder="按设备、现象或关键词检索" className="h-9 rounded-xl pl-9 text-[13px]" aria-label="检索经验" />
            <SearchIcon className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
          </div>
          <Input value={taskType} onChange={(e) => setTaskType(e.target.value)} placeholder="分类（如 anomaly_triage）" className="h-9 w-48 rounded-xl text-[13px]" aria-label="按分类筛选" />
          <Button type="submit" variant="outline" size="sm" className="h-9 rounded-xl font-bold" disabled={busy}>
            {busy ? <LoaderCircleIcon className="animate-spin" /> : '查询'}
          </Button>
        </form>

        {adding && (
          <form onSubmit={save} className="grid gap-3 rounded-xl border bg-surface/50 p-4">
            <div className="grid gap-2.5 sm:grid-cols-3">
              <label className="grid gap-1 text-[12px] font-bold">分类
                <Input value={form.task_type} onChange={(e) => setForm((x) => ({ ...x, task_type: e.target.value }))} placeholder="anomaly_triage" className="h-9 rounded-lg" />
              </label>
              <label className="grid gap-1 text-[12px] font-bold">结果
                <Select value={form.outcome} onValueChange={(v) => setForm((x) => ({ ...x, outcome: v }))}>
                  <SelectTrigger className="h-9 w-full rounded-lg"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    <SelectItem value="success">成功</SelectItem>
                    <SelectItem value="partial">部分有效</SelectItem>
                    <SelectItem value="failure">失败</SelectItem>
                  </SelectContent>
                </Select>
              </label>
              <label className="grid gap-1 text-[12px] font-bold">适用范围
                <Input value={form.context_summary} onChange={(e) => setForm((x) => ({ ...x, context_summary: e.target.value }))} placeholder="设备或产线" className="h-9 rounded-lg" />
              </label>
            </div>
            <label className="grid gap-1 text-[12px] font-bold">措施
              <Input value={form.action_taken} onChange={(e) => setForm((x) => ({ ...x, action_taken: e.target.value }))} placeholder="采取的操作" className="h-9 rounded-lg" />
            </label>
            <label className="grid gap-1 text-[12px] font-bold">经验结论
              <Textarea value={form.lesson} onChange={(e) => setForm((x) => ({ ...x, lesson: e.target.value }))} rows={2} placeholder="后续排障或调参要点" className="rounded-lg text-[13px]" />
            </label>
            <div className="flex justify-end gap-2">
              <Button type="button" variant="ghost" size="sm" onClick={() => setAdding(false)}>取消</Button>
              <Button type="submit" size="sm" className="rounded-lg font-bold" disabled={busy || !form.lesson.trim()}>保存</Button>
            </div>
          </form>
        )}

        {items && !items.length && <p className="py-6 text-center text-[13px] text-muted-foreground">暂无经验记录</p>}
        {items && items.length > 0 && (
          <ul className="grid gap-2">
            {items.map((x, idx) => {
              const oc = OUTCOME_TONE[x.outcome] ?? { label: x.outcome, cls: 'bg-surface text-muted-foreground' };
              return (
                <li key={x.id ?? idx} className="grid gap-1.5 rounded-xl border p-3.5 text-[13px]">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className={cn('rounded-md px-1.5 py-px text-[11px] font-bold', oc.cls)}>{oc.label}</span>
                    <span className="rounded-md bg-surface px-1.5 py-px font-mono text-[11.5px] font-bold text-muted-foreground">{x.task_type}</span>
                    {x.context_summary && <span className="text-[12px] text-muted-foreground">{x.context_summary}</span>}
                    <span className="ml-auto text-[11.5px] text-muted-foreground tabular-nums">
                      {x.confidence ? `${Math.round(x.confidence * 100)}%` : ''}{x.created_at ? ` · ${fmtTime(x.created_at)}` : ''}
                    </span>
                  </div>
                  <p className="font-bold leading-snug">{x.lesson}</p>
                  {x.action_taken && <p className="text-[12.5px] text-muted-foreground">措施：{x.action_taken}</p>}
                </li>
              );
            })}
          </ul>
        )}
      </div>
    </Panel>
  );
}

/** Dual-Graph Workflows, Capability Planner, and Execution Cost/Audit view. */
export function WorkflowsView({ company, admin }: { company: string; admin: boolean }) {
  const [ov, setOv] = useState<api.DualGraphOverview | null>(null);
  const [error, setError] = useState<string>();
  const [wf, setWf] = useState('factory_triage');
  const [f1, setF1] = useState('');
  const [f2, setF2] = useState('');
  const [rawInput, setRawInput] = useState('{}');
  const [running, setRunning] = useState(false);
  const [installing, setInstalling] = useState<string | null>(null);
  const [detail, setDetail] = useState<api.WorkflowInstance | null>(null);
  const [forkReason, setForkReason] = useState('');
  const [forking, setForking] = useState<string | null>(null);
  const [targetType, setTargetType] = useState('ImpactPaths');
  const [availTypes, setAvailTypes] = useState('FactoryEntityName');
  const [planRes, setPlanRes] = useState<api.CapabilityPlanChainResponse | null>(null);
  const [planning, setPlanning] = useState(false);
  const [audit, setAudit] = useState<api.ExecutionAuditResponse | null>(null);

  const load = useCallback(() => {
    api.workflows(company).then((v) => { setOv(v); setError(undefined); }, (e: Error) => setError(e.message));
    if (admin) api.knowledgeExecutionAudit(company, 30).then(setAudit, () => setAudit(null));
  }, [company, admin]);

  useEffect(load, [load]);

  const install = async (tpl: string) => {
    setInstalling(tpl);
    try {
      const r = await api.installWorkflow(company, tpl);
      toast.success(`已安装 ${r.workflow_id || tpl}`);
      load();
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setInstalling(null);
    }
  };

  const run = async (e: React.FormEvent) => {
    e.preventDefault();
    setRunning(true);
    try {
      let input: Record<string, unknown>;
      if (wf === 'factory_triage') input = { asset: f1.trim(), symptom: f2.trim() };
      else if (wf === 'factory_impact') input = { target: f1.trim(), change: f2.trim() };
      else input = JSON.parse(rawInput || '{}') as Record<string, unknown>;
      const inst = await api.runWorkflow(company, wf, input);
      setDetail(inst);
      toast.success(`工作流 ${inst.definition_id}：${WF_STATUS[inst.status]?.label ?? inst.status}`);
      load();
    } catch (err) {
      toast.error((err as Error).message);
    } finally {
      setRunning(false);
    }
  };

  const inspect = async (id: string) => {
    try {
      setDetail(await api.workflowInstance(company, id));
    } catch (e) {
      toast.error((e as Error).message);
    }
  };

  const fork = async (nodeId: string) => {
    if (!detail) return;
    setForking(nodeId);
    try {
      const next = await api.forkWorkflow(company, {
        source_instance_id: detail.id,
        from_node_id: nodeId,
        reason: forkReason.trim() || undefined,
      });
      setDetail(next);
      setForkReason('');
      toast.success(`已从 ${nodeId} 分叉：${next.id}`);
      load();
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setForking(null);
    }
  };

  const plan = async (e: React.FormEvent) => {
    e.preventDefault();
    setPlanning(true);
    try {
      const avail = availTypes.split(/[,，]/).map((s) => s.trim()).filter(Boolean);
      const isTool = targetType.startsWith('sf.');
      setPlanRes(await api.planToolChain(company, {
        ...(isTool ? { target_tool: targetType.trim() } : { target_type: targetType.trim() }),
        available_types: avail,
        max_depth: 5,
      }));
    } catch (err) {
      toast.error((err as Error).message);
    } finally {
      setPlanning(false);
    }
  };

  if (error) return <Panel title="工作流"><p className="text-[13px] text-destructive">{error}</p></Panel>;
  if (!ov) return <Panel title="工作流"><div className="grid h-32 place-items-center"><LoaderCircleIcon className="animate-spin text-muted-foreground" /></div></Panel>;

  const allFlows = [...ov.factory_flows, ...ov.templates.map((t) => t.name).filter((n) => !ov.factory_flows.includes(n))];
  const stats = ov.cost_stats;

  return (
    <div className="grid gap-5">
      <div className="grid gap-5 xl:grid-cols-[minmax(0,1fr)_400px]">
        <Panel
          title="双图谱工作流"
          aside={admin && (
            <Button size="sm" variant="outline" className="rounded-lg font-bold" disabled={installing !== null} onClick={() => install('factory')}>
              {installing === 'factory' ? <LoaderCircleIcon className="animate-spin" /> : <DownloadIcon />}初始化工厂流
            </Button>
          )}
        >
          <div className="grid gap-4">
            <form onSubmit={run} className="grid gap-3 rounded-xl border bg-surface/40 p-3.5">
              <div className="flex flex-wrap items-center gap-2">
                <Select value={wf} onValueChange={setWf}>
                  <SelectTrigger className="h-9 w-52 rounded-lg font-mono text-[12.5px] font-bold"><SelectValue /></SelectTrigger>
                  <SelectContent>
                    {allFlows.map((id) => <SelectItem key={id} value={id} className="font-mono">{id}</SelectItem>)}
                  </SelectContent>
                </Select>
                {admin && !ov.factory_flows.includes(wf) && (
                  <Button type="button" size="sm" variant="outline" className="h-9 rounded-lg" disabled={installing !== null} onClick={() => install(wf)}>
                    {installing === wf ? <LoaderCircleIcon className="animate-spin" /> : '安装模板'}
                  </Button>
                )}
                <Button type="submit" size="sm" className="ml-auto h-9 rounded-lg font-bold" disabled={running}>
                  {running ? <LoaderCircleIcon className="animate-spin" /> : <PlayIcon />}运行
                </Button>
              </div>
              {wf === 'factory_triage' ? (
                <div className="grid gap-2 sm:grid-cols-2">
                  <Input value={f1} onChange={(e) => setF1(e.target.value)} placeholder="设备/工位（如 IH-101）" className="h-9 rounded-lg text-[13px]" />
                  <Input value={f2} onChange={(e) => setF2(e.target.value)} placeholder="异常现象" className="h-9 rounded-lg text-[13px]" />
                </div>
              ) : wf === 'factory_impact' ? (
                <div className="grid gap-2 sm:grid-cols-2">
                  <Input value={f1} onChange={(e) => setF1(e.target.value)} placeholder="拟变更对象" className="h-9 rounded-lg text-[13px]" />
                  <Input value={f2} onChange={(e) => setF2(e.target.value)} placeholder="变更内容" className="h-9 rounded-lg text-[13px]" />
                </div>
              ) : (
                <Textarea value={rawInput} onChange={(e) => setRawInput(e.target.value)} rows={2} className="font-mono text-[12px]" aria-label="输入 JSON" />
              )}
            </form>

            {ov.instances.length > 0 ? (
              <Table>
                <TableHeader>
                  <TableRow className="text-[12px]">
                    <TableHead>实例</TableHead><TableHead>工作流</TableHead><TableHead>状态</TableHead><TableHead className="text-right">更新时间</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {ov.instances.map((x) => {
                    const st = WF_STATUS[x.status] ?? { label: x.status, cls: 'bg-surface text-muted-foreground' };
                    return (
                      <TableRow key={x.id} className={cn('cursor-pointer text-[13px]', detail?.id === x.id && 'bg-brand-soft/40')} onClick={() => inspect(x.id)}>
                        <TableCell className="font-mono text-[12px]">{x.id.slice(0, 14)}</TableCell>
                        <TableCell className="font-mono font-bold">{x.definition_id}</TableCell>
                        <TableCell><span className={cn('rounded-md px-1.5 py-px text-[11px] font-bold', st.cls)}>{st.label}</span></TableCell>
                        <TableCell className="text-right text-[12px] text-muted-foreground tabular-nums">{fmtTime(x.updated_at)}</TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            ) : <p className="py-4 text-center text-[13px] text-muted-foreground">暂无执行实例</p>}
          </div>
        </Panel>

        <div className="grid content-start gap-5">
          {detail && (
            <Panel title={<span className="font-mono text-[13.5px]">{detail.definition_id} · {detail.id.slice(0, 10)}</span>}>
              <div className="grid gap-3">
                {detail.error && <p className="rounded-lg bg-danger-soft px-2.5 py-1.5 text-[12px] text-destructive">{detail.error}</p>}
                <Input value={forkReason} onChange={(e) => setForkReason(e.target.value)} placeholder="分叉重跑说明（可选）" className="h-8 rounded-lg text-[12.5px]" />
                <ol className="grid gap-2">
                  {detail.nodes.map((n) => {
                    const st = WF_STATUS[n.state] ?? { label: n.state, cls: 'bg-surface text-muted-foreground' };
                    return (
                      <li key={n.id} className="grid gap-1.5 rounded-xl border p-2.5 text-[12.5px]">
                        <div className="flex items-center gap-2">
                          <b className="font-mono">{n.id}</b>
                          <span className={cn('rounded-md px-1.5 py-px text-[11px] font-bold', st.cls)}>{st.label}</span>
                          {n.passed != null && (
                            <span className={cn('rounded-md px-1.5 py-px text-[11px] font-bold', n.passed ? 'bg-success-soft text-success' : 'bg-danger-soft text-destructive')}>
                              {n.passed ? '核验通过' : '核验未过'}
                            </span>
                          )}
                          <Button type="button" variant="ghost" size="sm" className="ml-auto h-7 rounded-md px-2 text-[11.5px]" disabled={forking !== null} onClick={() => fork(n.id)}>
                            {forking === n.id ? <LoaderCircleIcon className="animate-spin" /> : <GitForkIcon className="size-3.5" />}分叉
                          </Button>
                        </div>
                        {n.name && <span className="text-[12px] text-muted-foreground">{n.name}</span>}
                        {n.error && <span className="text-[12px] text-destructive">{n.error}</span>}
                        {n.output && (
                          <pre className="max-h-36 overflow-auto rounded-lg bg-surface p-2 font-mono text-[11px] leading-relaxed">{JSON.stringify(n.output, null, 2)}</pre>
                        )}
                      </li>
                    );
                  })}
                </ol>
              </div>
            </Panel>
          )}

          <Panel title="工具链规划">
            <form onSubmit={plan} className="grid gap-2.5">
              <div className="grid gap-2">
                <Input value={targetType} onChange={(e) => setTargetType(e.target.value)} placeholder="目标类型或工具（如 ImpactPaths）" className="h-9 rounded-lg font-mono text-[12.5px]" />
                <Input value={availTypes} onChange={(e) => setAvailTypes(e.target.value)} placeholder="已有类型（逗号分隔）" className="h-9 rounded-lg font-mono text-[12.5px]" />
              </div>
              <Button type="submit" size="sm" variant="outline" className="w-fit rounded-lg font-bold" disabled={planning || !targetType.trim()}>
                {planning ? <LoaderCircleIcon className="animate-spin" /> : <SparklesIcon />}生成链路
              </Button>
              {planRes && (
                <div className="grid gap-1.5 rounded-xl border p-3 text-[12.5px]">
                  <div className="flex items-center gap-2">
                    <span className={cn('rounded-md px-1.5 py-px text-[11px] font-bold', planRes.found ? 'bg-success-soft text-success' : 'bg-warning-soft text-warning')}>
                      {planRes.found ? `${planRes.steps.length} 步` : '未连通'}
                    </span>
                    {planRes.avg_trust_score ? <span className="text-[11.5px] text-muted-foreground tabular-nums">信任 {planRes.avg_trust_score.toFixed(2)}</span> : null}
                  </div>
                  {planRes.steps.map((s) => (
                    <div key={s.step} className="flex items-center gap-2 font-mono text-[12px]">
                      <span className="text-muted-foreground">{s.step}.</span>
                      <b>{s.tool}</b>
                      {s.cluster && <span className="rounded bg-surface px-1 text-[11px] text-muted-foreground">{s.cluster}</span>}
                    </div>
                  ))}
                  {!!planRes.missing_types?.length && <p className="text-[12px] text-warning">缺少：{planRes.missing_types.join('、')}</p>}
                </div>
              )}
            </form>
            {ov.capabilities.length > 0 && (
              <div className="mt-3 flex flex-wrap gap-1.5 border-t pt-3">
                {ov.capabilities.map((c) => (
                  <span key={c.name} title={c.description} className="rounded-md bg-surface px-2 py-0.5 font-mono text-[11.5px] font-semibold">
                    {c.name}
                  </span>
                ))}
              </div>
            )}
          </Panel>
        </div>
      </div>

      {admin && stats && (
        <Panel title="执行统计与治理审计">
          <div className="grid gap-4">
            <ul className="grid grid-cols-2 gap-3 sm:grid-cols-5">
              <li className="grid gap-0.5 rounded-xl bg-surface p-3"><span className="text-[12px] font-bold text-muted-foreground">运行次数</span><b className="text-[20px] font-extrabold tabular-nums">{stats.runs_inspected}</b></li>
              <li className="grid gap-0.5 rounded-xl bg-surface p-3"><span className="text-[12px] font-bold text-muted-foreground">工具/模型调用</span><b className="text-[20px] font-extrabold tabular-nums">{stats.total_calls}</b></li>
              <li className="grid gap-0.5 rounded-xl bg-surface p-3"><span className="text-[12px] font-bold text-muted-foreground">成功率</span><b className="text-[20px] font-extrabold tabular-nums">{(stats.success_rate * 100).toFixed(1)}%</b></li>
              <li className="grid gap-0.5 rounded-xl bg-surface p-3"><span className="text-[12px] font-bold text-muted-foreground">Token</span><b className="text-[20px] font-extrabold tabular-nums">{stats.total_tokens.toLocaleString()}</b></li>
              <li className="grid gap-0.5 rounded-xl bg-surface p-3"><span className="text-[12px] font-bold text-muted-foreground">累计成本</span><b className="text-[20px] font-extrabold tabular-nums">{fmtUSD(stats.total_cost_usd)}</b></li>
            </ul>
            {audit && audit.records.length > 0 && (
              <Table>
                <TableHeader>
                  <TableRow className="text-[12px]">
                    <TableHead>时间</TableHead><TableHead>步骤</TableHead><TableHead>角色</TableHead><TableHead>模型</TableHead><TableHead>状态</TableHead><TableHead className="text-right">成本</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {audit.records.slice(0, 20).map((r) => (
                    <TableRow key={r.step_id} className="text-[12.5px]">
                      <TableCell className="text-muted-foreground tabular-nums">{fmtTime(r.started_at)}</TableCell>
                      <TableCell className="font-mono">{r.name || r.kind}</TableCell>
                      <TableCell>{r.access_role || '—'}</TableCell>
                      <TableCell className="font-mono text-[12px] text-muted-foreground">{r.model_id || '—'}</TableCell>
                      <TableCell>{r.status}</TableCell>
                      <TableCell className="text-right tabular-nums">{r.cost_usd ? fmtUSD(r.cost_usd) : '—'}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            )}
          </div>
        </Panel>
      )}
    </div>
  );
}

/** GraphHealth diagnostics & Memory Conflicts Scanner. */
export function DiagnosticsView({ company, admin }: { company: string; admin: boolean }) {
  const [health, setHealth] = useState<api.GraphHealthReport | null>(null);
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [scanning, setScanning] = useState(false);
  const [conflicts, setConflicts] = useState<api.MemoryConflictsScanResponse | null>(null);

  const load = useCallback(async () => {
    setBusy(true);
    try {
      setHealth(await api.knowledgeHealth(company));
      setError(undefined);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }, [company]);

  useEffect(() => { load(); }, [load]);

  const scan = async () => {
    setScanning(true);
    try {
      setConflicts(await api.knowledgeConflictsScan(company, true));
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setScanning(false);
    }
  };

  if (error) return <Panel title="图谱诊断"><p className="text-[13px] text-destructive">{error}</p></Panel>;
  if (!health) return <Panel title="图谱诊断"><div className="grid h-32 place-items-center"><LoaderCircleIcon className="animate-spin text-muted-foreground" /></div></Panel>;

  return (
    <div className="grid gap-5">
      <Panel
        title="图谱健康"
        aside={
          <Button variant="outline" size="sm" className="rounded-lg font-bold" disabled={busy} onClick={load}>
            <RefreshCwIcon className={cn(busy && 'animate-spin')} />刷新
          </Button>
        }
      >
        <div className="grid gap-4">
          <div className={cn('flex items-center gap-2 rounded-xl px-3.5 py-2.5 text-[13px] font-bold', health.healthy ? 'bg-success-soft text-success' : 'bg-warning-soft text-warning')}>
            {health.healthy ? <CheckCircle2Icon className="size-4" /> : <AlertTriangleIcon className="size-4" />}
            <span>{health.healthy ? '健康' : `告警：${health.alerts?.join('、') || '需关注'}`}</span>
          </div>

          <ul className="grid grid-cols-2 gap-3 md:grid-cols-4">
            <li className="grid gap-0.5 rounded-xl bg-surface p-3">
              <span className="text-[12px] font-bold text-muted-foreground">活跃节点</span>
              <b className="text-[20px] font-extrabold tabular-nums">{health.freshness?.live_nodes ?? '—'}</b>
              {health.freshness && <small className="text-[11.5px] text-muted-foreground tabular-nums">中位 {health.freshness.median_age_hours.toFixed(1)}h · 最老 {health.freshness.max_age_hours.toFixed(1)}h</small>}
            </li>
            <li className="grid gap-0.5 rounded-xl bg-surface p-3">
              <span className="text-[12px] font-bold text-muted-foreground">本体覆盖</span>
              <b className="text-[20px] font-extrabold tabular-nums">
                {health.ontology_coverage ? `${Math.round(health.ontology_coverage.coverage_ratio * 100)}%` : '—'}
              </b>
              {health.ontology_coverage && <small className="text-[11.5px] text-muted-foreground tabular-nums">{health.ontology_coverage.populated_object_types}/{health.ontology_coverage.declared_object_types} 类</small>}
            </li>
            <li className="grid gap-0.5 rounded-xl bg-surface p-3">
              <span className="text-[12px] font-bold text-muted-foreground">召回 P50 / P95</span>
              <b className="text-[20px] font-extrabold tabular-nums">
                {health.recall_latency && health.recall_latency.sample_count > 0 ? `${health.recall_latency.p50_ms} / ${health.recall_latency.p95_ms} ms` : '—'}
              </b>
              {health.recall_latency && <small className="text-[11.5px] text-muted-foreground tabular-nums">{health.recall_latency.sample_count} 次采样</small>}
            </li>
            <li className="grid gap-0.5 rounded-xl bg-surface p-3">
              <span className="text-[12px] font-bold text-muted-foreground">中位出/入度</span>
              <b className="text-[20px] font-extrabold tabular-nums">
                {health.degree ? `${health.degree.median_out.toFixed(1)} / ${health.degree.median_in.toFixed(1)}` : '—'}
              </b>
              {health.degree?.alert && <small className="text-[11.5px] text-warning">存在高中心度枢纽</small>}
            </li>
          </ul>
        </div>
      </Panel>

      {admin && (
        <Panel
          title="记忆冲突扫描"
          aside={
            <Button size="sm" variant="outline" className="rounded-lg font-bold" disabled={scanning} onClick={scan}>
              {scanning ? <LoaderCircleIcon className="animate-spin" /> : <ShieldAlertIcon />}扫描
            </Button>
          }
        >
          {!conflicts ? (
            <p className="text-[13px] text-muted-foreground"><ActivityIcon className="mr-1.5 inline size-4" />点击扫描检测冲突记忆</p>
          ) : (
            <div className="grid gap-3">
              <p className="text-[12.5px] text-muted-foreground tabular-nums">
                扫描 {conflicts.scanned_memories} 条 · 候选 {conflicts.findings.length} 处 · 待审 {conflicts.raised} 项
              </p>
              {conflicts.findings.length > 0 ? (
                <ul className="grid gap-2">
                  {conflicts.findings.map((f) => (
                    <li key={f.pair_key} className="grid gap-1 rounded-xl border p-3 text-[12.5px]">
                      <div className="flex items-center gap-2">
                        <span className="rounded-md bg-surface px-1.5 py-px font-mono text-[11px] font-bold text-muted-foreground">{f.source}</span>
                        {f.verdict && <span className="rounded-md bg-warning-soft px-1.5 py-px text-[11px] font-bold text-warning">{f.verdict}</span>}
                        {f.relation_type && <span className="font-mono text-[11.5px] text-muted-foreground">{f.relation_type}</span>}
                      </div>
                      <p className="text-muted-foreground">旧：{f.old_excerpt}</p>
                      <p className="font-semibold">新：{f.new_excerpt}</p>
                    </li>
                  ))}
                </ul>
              ) : <p className="text-[13px] text-success">未发现冲突</p>}
            </div>
          )}
        </Panel>
      )}
    </div>
  );
}
