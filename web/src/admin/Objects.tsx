// 记录: the kinds of thing a company keeps records of, as its administrators define them (fields
// and their kinds), and the records of each — listed, searched, added, changed, deleted.
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { toast } from 'sonner';
import { ArrowDownIcon, ArrowUpIcon, DownloadIcon, FileUpIcon, PencilIcon, PlusIcon, SearchIcon, Trash2Icon } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Textarea } from '@/components/ui/textarea';
import { cn } from '@/lib/utils';
import type * as api from './api';
import { ApiError } from './api';
import * as O from './objectsApi';
import { Panel } from './Panel';
import { Empty, Field, FormDialog, Pick, Text } from './StoreForm';

const problemsOf = (e: unknown) => (e instanceof ApiError && e.problems.length ? e.problems : [(e as Error).message]);

export function ObjectsPanel({ c }: { c: api.Company }) {
  const [types, setTypes] = useState<O.ObjType[] | null>(null);
  const [error, setError] = useState<string>();
  const [pick, setPick] = useState<string>();
  const [editType, setEditType] = useState<O.ObjType | 'new' | null>(null);
  const load = useCallback(() => O.types(c.id).then((t) => { setTypes(t); setError(undefined); }, (e) => setError((e as Error).message)), [c.id]);
  useEffect(() => { load(); }, [load]);
  const file = useRef<HTMLInputElement>(null);
  if (error) return <Panel><p className="text-[13px] text-destructive">{error}</p></Panel>;
  if (!types) return null;
  const current = types.find((t) => t.id === pick) ?? types[0];

  const download = async () => {
    const b = await O.exportAll(c.id);
    const url = URL.createObjectURL(new Blob([JSON.stringify(b, null, 2)], { type: 'application/json' }));
    const a = document.createElement('a');
    a.href = url; a.download = `${c.id}-records.json`; a.click();
    URL.revokeObjectURL(url);
  };
  const upload = async (f: File) => {
    try {
      await O.importAll(c.id, JSON.parse(await f.text()) as O.Bundle);
      toast.success('已导入');
      load();
    } catch (e) { toast.error((e as Error).message); }
  };

  return (
    <div className="grid gap-5">
      <Panel title="类型" aside={<>
        <Button variant="outline" size="sm" className="rounded-lg" onClick={() => file.current?.click()}><FileUpIcon />导入</Button>
        <Button variant="outline" size="sm" className="rounded-lg" disabled={types.length === 0} onClick={download}><DownloadIcon />导出</Button>
        <Button size="sm" className="rounded-lg font-bold" onClick={() => setEditType('new')}><PlusIcon />新类型</Button>
        <input ref={file} type="file" accept="application/json,.json" hidden onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ''; if (f) upload(f); }} />
      </>}>
        {types.length === 0 ? (
          <Empty title="还没有类型" />
        ) : (
          <div className="flex flex-wrap gap-2">
            {types.map((t) => (
              <button key={t.id} type="button" onClick={() => setPick(t.id)}
                className={cn('rounded-full border px-3 py-1.5 text-[13px] font-bold transition-colors', t.id === current?.id ? 'border-primary bg-brand-soft text-primary' : 'hover:bg-surface')}>
                {t.name}<small className="ml-1.5 font-normal tabular-nums text-muted-foreground">{t.records}</small>
              </button>
            ))}
          </div>
        )}
      </Panel>
      {current && <RecordsPanel key={current.id} c={c.id} type={current} types={types} onEdit={() => setEditType(current)} onChanged={load} />}
      {editType && (
        <TypeDialog c={c.id} types={types} type={editType === 'new' ? null : editType} onClose={() => setEditType(null)}
          onSaved={(t) => { setEditType(null); setPick(t.id); load(); }}
          onDeleted={() => { setEditType(null); setPick(undefined); load(); }} />
      )}
    </div>
  );
}

function RecordsPanel({ c, type, types, onEdit, onChanged }: { c: string; type: O.ObjType; types: O.ObjType[]; onEdit(): void; onChanged(): void }) {
  const [page, setPage] = useState<O.Page | null>(null);
  const [q, setQ] = useState('');
  const [limit, setLimit] = useState(100);
  const [open, setOpen] = useState<O.ObjRecord | 'new' | null>(null);
  const [titles, setTitles] = useState(new Map<string, string>());
  const load = useCallback(() => O.records(c, type.id, { q, limit }).then(setPage, (e) => toast.error((e as Error).message)), [c, type.id, q, limit]);
  useEffect(() => { const t = setTimeout(load, q ? 250 : 0); return () => clearTimeout(t); }, [load, q]);
  // the records a ref field points at, by id, to show their titles
  const refTypes = useMemo(() => [...new Set(type.fields.filter((f) => f.kind === 'ref' && f.to).map((f) => f.to!))], [type]);
  useEffect(() => {
    Promise.all(refTypes.map((t) => O.records(c, t, { limit: 500 }))).then((ps) => {
      const m = new Map<string, string>();
      for (const p of ps) for (const r of p.records) m.set(r.id, r.title);
      setTitles(m);
    }, () => {});
  }, [c, refTypes, page]);
  const cols = type.fields.slice(0, 6);

  return (
    <Panel title={type.name} aside={<>
      <div className="relative">
        <SearchIcon className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground" />
        <Input className="h-8 w-[180px] rounded-lg pl-8 text-[13px] max-sm:w-[130px]" value={q} placeholder="搜索" onChange={(e) => setQ(e.target.value)} />
      </div>
      <Button variant="outline" size="sm" className="rounded-lg" onClick={onEdit}><PencilIcon />字段</Button>
      <Button size="sm" className="rounded-lg font-bold" onClick={() => setOpen('new')}><PlusIcon />新建</Button>
    </>}>
      {!page ? null : page.total === 0 && !q ? (
        <Empty title="还没有记录" />
      ) : (
        <>
          <Table>
            <TableHeader>
              <TableRow className="text-[12px]">
                {cols.map((f, i) => <TableHead key={f.key} className={cn(i > 1 && 'max-md:hidden', i > 3 && 'max-lg:hidden')}>{f.label}</TableHead>)}
                <TableHead className="max-sm:hidden">更新</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {page.records.map((r) => (
                <TableRow key={r.id} className="cursor-pointer" onClick={() => setOpen(r)}>
                  {cols.map((f, i) => (
                    <TableCell key={f.key} className={cn('max-w-[260px] truncate text-[12.5px]', i === 0 && 'font-bold', i > 1 && 'max-md:hidden', i > 3 && 'max-lg:hidden')}>
                      {O.show(f, r.data[f.key], titles)}
                    </TableCell>
                  ))}
                  <TableCell className="text-[12px] whitespace-nowrap text-muted-foreground tabular-nums max-sm:hidden">{r.updated.slice(5, 16).replace('T', ' ')}{r.by && ` ${r.by}`}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          {page.total > page.records.length && (
            <div className="mt-3 flex justify-center"><Button variant="outline" size="sm" className="rounded-lg" onClick={() => setLimit((l) => l + 100)}>再看 100 条（共 {page.total}）</Button></div>
          )}
        </>
      )}
      {open && (
        <RecordDialog c={c} type={type} types={types} record={open === 'new' ? null : open} onClose={() => setOpen(null)}
          onSaved={() => { setOpen(null); load(); onChanged(); }} />
      )}
    </Panel>
  );
}

function RecordDialog({ c, type, types, record, onClose, onSaved }: {
  c: string; type: O.ObjType; types: O.ObjType[]; record: O.ObjRecord | null; onClose(): void; onSaved(): void;
}) {
  const [data, setData] = useState<Record<string, O.Value | null>>(() => ({ ...(record?.data ?? {}) }));
  const [id, setId] = useState('');
  const [problems, setProblems] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [refs, setRefs] = useState<Record<string, [string, string][]>>({});
  useEffect(() => {
    for (const f of type.fields) {
      if (f.kind === 'ref' && f.to) O.records(c, f.to, { limit: 500 }).then((p) => setRefs((r) => ({ ...r, [f.key]: p.records.map((x) => [x.id, x.title]) })), () => {});
    }
  }, [c, type]);
  const set = (k: string, v: O.Value | null) => setData((d) => ({ ...d, [k]: v }));
  const save = async () => {
    setBusy(true);
    try {
      // what was cleared goes as null, so an update takes it away
      const out: Record<string, O.Value | null> = {};
      for (const f of type.fields) {
        const v = data[f.key];
        if (v === undefined || v === '' || v === null) { if (record && record.data[f.key] !== undefined) out[f.key] = null; } else out[f.key] = v;
      }
      if (record) await O.updateRecord(c, type.id, record.id, out);
      else await O.createRecord(c, type.id, { id: id.trim() || undefined, data: out });
      onSaved();
    } catch (e) { setProblems(problemsOf(e)); } finally { setBusy(false); }
  };
  const remove = async () => {
    if (!record) return;
    setBusy(true);
    try { await O.deleteRecord(c, type.id, record.id); onSaved(); } catch (e) { setProblems(problemsOf(e)); } finally { setBusy(false); }
  };
  void types;

  return (
    <FormDialog open onOpenChange={(v) => !v && onClose()} title={record ? record.title : `新${type.name}`} problems={problems} busy={busy} onSave={save} save="保存">
      {type.fields.map((f) => (
        <Field key={f.key} label={f.label + (f.required ? ' *' : '') + (f.unit ? `（${f.unit}）` : '')} wide={f.kind === 'longtext'}>
          <ValueInput f={f} v={data[f.key]} refs={refs[f.key]} onChange={(v) => set(f.key, v)} />
        </Field>
      ))}
      {!record && <Field label="编号"><Text value={id} onChange={setId} /></Field>}
      {record && (
        <div className="col-span-2 flex items-center gap-2 text-[12px] text-muted-foreground max-sm:col-span-1">
          <span className="tabular-nums">{record.id}</span>
          <Button type="button" variant="ghost" size="sm" className="ml-auto rounded-lg text-destructive" disabled={busy} onClick={remove}><Trash2Icon />删除</Button>
        </div>
      )}
    </FormDialog>
  );
}

function ValueInput({ f, v, refs, onChange }: { f: O.ObjField; v: O.Value | null | undefined; refs?: [string, string][]; onChange(v: O.Value | null): void }) {
  const s = v === undefined || v === null ? '' : String(v);
  switch (f.kind) {
    case 'longtext':
      return <Textarea className="min-h-20 rounded-lg" value={s} onChange={(e) => onChange(e.target.value)} />;
    case 'number':
    case 'integer':
      return <Text type="number" value={s} onChange={(x) => onChange(x === '' ? null : Number(x))} />;
    case 'bool':
      return <Pick value={v === undefined || v === null ? '' : v ? 'true' : 'false'} onChange={(x) => onChange(x === 'true')} options={[['true', '是'], ['false', '否']]} />;
    case 'date':
      return <Text type="date" value={s} onChange={(x) => onChange(x || null)} />;
    case 'datetime':
      return <Text type="datetime-local" value={s.slice(0, 16)} onChange={(x) => onChange(x || null)} />;
    case 'select':
      return <Pick value={s} onChange={onChange} options={(f.options ?? []).map((o) => [o, o])} />;
    case 'ref':
      return <Pick value={s} onChange={onChange} options={refs ?? []} />;
    default:
      return <Text value={s} onChange={onChange} />;
  }
}

const blankField = (): O.ObjField => ({ key: '', label: '', kind: 'text' });

function TypeDialog({ c, types, type, onClose, onSaved, onDeleted }: {
  c: string; types: O.ObjType[]; type: O.ObjType | null; onClose(): void; onSaved(t: O.ObjType): void; onDeleted(): void;
}) {
  const [id, setId] = useState(type?.id ?? '');
  const [name, setName] = useState(type?.name ?? '');
  const [title, setTitle] = useState(type?.title ?? '');
  const [fields, setFields] = useState<O.ObjField[]>(() => type?.fields.map((f) => ({ ...f })) ?? [blankField()]);
  const [problems, setProblems] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [sure, setSure] = useState(false);
  const setF = (i: number, p: Partial<O.ObjField>) => setFields((fs) => fs.map((f, j) => (j === i ? { ...f, ...p } : f)));
  const move = (i: number, d: number) => setFields((fs) => { const n = [...fs]; [n[i], n[i + d]] = [n[i + d], n[i]]; return n; });
  const save = async () => {
    setBusy(true);
    try { onSaved(await O.saveType(c, { id: id.trim(), name, title: title || undefined, fields })); } catch (e) { setProblems(problemsOf(e)); } finally { setBusy(false); }
  };
  const remove = async () => {
    if (type && type.records > 0 && !sure) { setSure(true); return; }
    setBusy(true);
    try { await O.deleteType(c, type!.id, sure); onDeleted(); } catch (e) { setProblems(problemsOf(e)); } finally { setBusy(false); }
  };
  const others = types.filter((t) => t.id !== type?.id);

  return (
    <FormDialog open onOpenChange={(v) => !v && onClose()} title={type ? type.name : '新类型'} problems={problems} busy={busy} onSave={save} save="保存">
      <Field label="名称"><Text value={name} onChange={setName} /></Field>
      <Field label="编号">{type ? <Input className="h-9 rounded-lg" value={id} disabled /> : <Text value={id} onChange={setId} placeholder="die" />}</Field>
      <div className="col-span-2 grid gap-2 max-sm:col-span-1">
        <b className="text-[12.5px]">字段</b>
        {fields.map((f, i) => (
          <div key={i} className="grid grid-cols-[1fr_1fr_110px_auto] items-start gap-1.5 rounded-xl bg-surface p-2 max-sm:grid-cols-2">
            <Input className="h-8 rounded-lg text-[13px]" value={f.label} placeholder="名称" onChange={(e) => setF(i, { label: e.target.value })} />
            <Input className="h-8 rounded-lg text-[13px]" value={f.key} placeholder="编号" onChange={(e) => setF(i, { key: e.target.value })} />
            <Pick value={f.kind} onChange={(k) => setF(i, { kind: k as O.Kind })} options={O.KINDS.map((k) => [k, O.KIND_LABEL[k]])} />
            <div className="flex items-center gap-0.5 max-sm:justify-end">
              <Button type="button" variant="ghost" size="icon-sm" aria-label="上移" title="上移" disabled={i === 0} onClick={() => move(i, -1)}><ArrowUpIcon /></Button>
              <Button type="button" variant="ghost" size="icon-sm" aria-label="下移" title="下移" disabled={i === fields.length - 1} onClick={() => move(i, 1)}><ArrowDownIcon /></Button>
              <Button type="button" variant="ghost" size="icon-sm" aria-label="删除字段" title="删除字段" disabled={fields.length === 1} onClick={() => setFields((fs) => fs.filter((_, j) => j !== i))}><Trash2Icon /></Button>
            </div>
            {f.kind === 'select' && (
              <Input className="col-span-2 h-8 rounded-lg text-[13px]" value={(f.options ?? []).join('，')} placeholder="选项，用逗号分开"
                onChange={(e) => setF(i, { options: e.target.value.split(/[,，、]/) })} />
            )}
            {f.kind === 'ref' && (
              <div className="col-span-2"><Pick value={f.to ?? ''} onChange={(t) => setF(i, { to: t })} options={[...others, ...(type ? [type] : [])].map((t) => [t.id, t.name])} placeholder="指向哪个类型" /></div>
            )}
            {(f.kind === 'number' || f.kind === 'integer') && (
              <Input className="h-8 rounded-lg text-[13px]" value={f.unit ?? ''} placeholder="单位" onChange={(e) => setF(i, { unit: e.target.value })} />
            )}
            <label className="col-span-2 flex items-center gap-1.5 self-center text-[12.5px]">
              <Checkbox checked={!!f.required} onCheckedChange={(v) => setF(i, { required: v === true })} />必填
            </label>
          </div>
        ))}
        <Button type="button" variant="outline" size="sm" className="justify-self-start rounded-lg" onClick={() => setFields((fs) => [...fs, blankField()])}><PlusIcon />加字段</Button>
      </div>
      <Field label="标题字段">
        <Pick value={title} onChange={setTitle} options={fields.filter((f) => f.key).map((f) => [f.key, f.label || f.key])} placeholder="第一个文字字段" />
      </Field>
      {type && (
        <div className="col-span-2 flex items-center justify-end gap-2 max-sm:col-span-1">
          {sure && <span className="text-[12.5px] text-destructive">连同 {type.records} 条记录一起删？</span>}
          <Button type="button" variant="ghost" size="sm" className="rounded-lg text-destructive" disabled={busy} onClick={remove}><Trash2Icon />{sure ? '确定删除' : '删除类型'}</Button>
        </div>
      )}
    </FormDialog>
  );
}
