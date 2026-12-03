// The console's calls for what a company defines for itself: its types of record and the records.
import { call } from './api';

export const KINDS = ['text', 'longtext', 'number', 'integer', 'bool', 'date', 'datetime', 'select', 'ref'] as const;
export type Kind = (typeof KINDS)[number];
export const KIND_LABEL: Record<Kind, string> = {
  text: '文字', longtext: '长文字', number: '数字', integer: '整数', bool: '是/否', date: '日期', datetime: '时间', select: '选项', ref: '指向记录',
};

export interface ObjField { key: string; label: string; kind: Kind; options?: string[]; to?: string; unit?: string; required?: boolean }
export interface ObjType { id: string; name: string; title?: string; fields: ObjField[]; note?: string; created: string; updated: string; records: number }
export type Value = string | number | boolean;
export interface ObjRecord { id: string; type: string; data: Record<string, Value>; title: string; by?: string; created: string; updated: string }
export interface Page { records: ObjRecord[]; total: number }
export interface Bundle { types: ObjType[]; records?: Record<string, ObjRecord[]> }

const base = (c: string) => `/api/objects/${encodeURIComponent(c)}`;
const e = encodeURIComponent;

export const types = (c: string) => call<ObjType[]>('GET', `${base(c)}/types`);
export const saveType = (c: string, t: Pick<ObjType, 'id' | 'name' | 'title' | 'fields' | 'note'>) => call<ObjType>('PUT', `${base(c)}/types/${e(t.id)}`, t);
export const deleteType = (c: string, id: string, force = false) => call<{ ok: boolean }>('DELETE', `${base(c)}/types/${e(id)}${force ? '?force=1' : ''}`);
export const records = (c: string, type: string, q: { q?: string; field?: string; value?: string; limit?: number; offset?: number } = {}) => {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(q)) if (v !== undefined && v !== '') p.set(k, String(v));
  return call<Page>('GET', `${base(c)}/records/${e(type)}${p.size ? `?${p}` : ''}`);
};
export const createRecord = (c: string, type: string, r: { id?: string; data: Record<string, Value | null> }) => call<ObjRecord>('POST', `${base(c)}/records/${e(type)}`, r);
export const updateRecord = (c: string, type: string, id: string, data: Record<string, Value | null>) => call<ObjRecord>('PATCH', `${base(c)}/records/${e(type)}/${e(id)}`, { data });
export const deleteRecord = (c: string, type: string, id: string) => call<{ ok: boolean }>('DELETE', `${base(c)}/records/${e(type)}/${e(id)}`);
export const exportAll = (c: string) => call<Bundle>('GET', `${base(c)}/export`);
export const importAll = (c: string, b: Bundle) => call<{ ok: boolean }>('POST', `${base(c)}/import`, b);

/** A value as a list shows it. */
export function show(f: ObjField, v: Value | undefined, titles?: Map<string, string>): string {
  if (v === undefined || v === '') return '';
  if (f.kind === 'bool') return v ? '是' : '否';
  if (f.kind === 'datetime' && typeof v === 'string') return v.slice(0, 16).replace('T', ' ');
  if (f.kind === 'ref') return titles?.get(String(v)) ?? String(v);
  if (typeof v === 'number') return v.toLocaleString('zh-CN') + (f.unit ? ` ${f.unit}` : '');
  return String(v) + (f.unit && f.kind !== 'text' && f.kind !== 'longtext' ? ` ${f.unit}` : '');
}
