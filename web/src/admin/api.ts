// The console's calls to /api/admin. Shapes are the protocol's (src/protocol/sfp.ts).
import type { z } from 'zod';
import type * as P from '@/protocol/sfp';
import type { ShapeOverlay } from '@/config/overlay';
import type { CompanyCfg, IndustryCfg } from '@/config/schema';

export type Overview = z.infer<typeof P.AdminOverview>;
export type Me = z.infer<typeof P.AdminMe>;
export type Company = z.infer<typeof P.AdminCompany>;
export type IndustrySummary = z.infer<typeof P.IndustrySummary>;
export type Account = z.infer<typeof P.Account>;
export type IssueToken = z.infer<typeof P.IssueToken>;
export type IssuedToken = z.infer<typeof P.IssuedToken>;
export type CompanyCreated = z.infer<typeof P.CompanyCreated>;
export type AuditEntry = z.infer<typeof P.AuditEntry>;
export type Role = z.infer<typeof P.Role>;
export type ComposeEvent = z.infer<typeof P.ComposeEvent>;
export type ConsoleEvent = z.infer<typeof P.ConsoleEvent>;
export type ShapeRequest = z.infer<typeof P.ShapeRequest>;
export type ShapeEvent = z.infer<typeof P.ShapeEvent>;
export type ShapeAttempt = z.infer<typeof P.ShapeAttempt>;
export type ShapeDrawing = z.infer<typeof P.ShapeDrawing>;
export type SaveShape = z.infer<typeof P.SaveShape>;
export type ConsoleAction = z.infer<typeof P.ConsoleAction>;
export type KnowledgeOverview = z.infer<typeof P.KnowledgeOverview>;
export type KnowledgeAnswer = z.infer<typeof P.KnowledgeAnswer>;
export type Passage = z.infer<typeof P.Passage>;
export type EntityAnswer = z.infer<typeof P.EntityAnswer>;
export type KnowledgeGraph = z.infer<typeof P.KnowledgeGraph>;
export type EntityKind = z.infer<typeof P.EntityKind>;
export type Ontology = z.infer<typeof P.Ontology>;
export type OntologyInstances = z.infer<typeof P.OntologyInstances>;
export type OntologyThing = z.infer<typeof P.OntologyThing>;
export type OntologyGraph = z.infer<typeof P.OntologyGraph>;
export type OntFact = NonNullable<OntologyThing['facts']>[number];
export type SPARQLAnswer = z.infer<typeof P.SPARQLAnswer>;
export type TemplateSummary = z.infer<typeof P.TemplateSummary>;
export type Template = z.infer<typeof P.Template>;
export type SaveTemplate = z.infer<typeof P.SaveTemplate>;
export type Order = z.infer<typeof P.Order>;
export type OrderInput = z.infer<typeof P.OrderInput>;
export type OrderResults = z.infer<typeof P.OrderResults>;
export type ERPConfig = z.infer<typeof P.ERPConfig>;
export type ERPOverview = z.infer<typeof P.ERPOverview>;
export type PullResult = z.infer<typeof P.PullResult>;
export type CalibMachine = z.infer<typeof P.CalibMachine>;
export type CalibOutcomes = z.infer<typeof P.CalibOutcomes>;
export type ResidualPoint = z.infer<typeof P.Residuals>[number];
export type GuardSettings = z.infer<typeof P.GuardSettings>;
export type GuardOverview = z.infer<typeof P.GuardOverview>;
export type CommandRequest = z.infer<typeof P.CommandRequest>;
export type BrokerDevice = z.infer<typeof P.BrokerDevice>;
export type BrokerDevices = z.infer<typeof P.BrokerDevices>;
export type RegisterDevice = z.infer<typeof P.RegisterDevice>;
export type DeviceCredential = z.infer<typeof P.DeviceCredential>;
export type ChecksOverview = z.infer<typeof P.ChecksOverview>;
export type CheckForm = z.infer<typeof P.CheckForm>;
export type CheckField = z.infer<typeof P.CheckField>;
export type CheckRound = z.infer<typeof P.CheckRound>;
export type CheckSubmission = z.infer<typeof P.CheckSubmission>;
export type AnomalyReport = z.infer<typeof P.AnomalyReport>;
export type Anomaly = z.infer<typeof P.Anomaly>;
export type AnomalyResetResult = z.infer<typeof P.AnomalyResetResult>;

export class ApiError extends Error {
  constructor(public status: number, message: string, public problems: string[] = []) {
    super(message);
  }
}

const KEY = 'sf-token';

/** The token this tab signed in with: ?token= once, then kept for the tab (as the twin does). */
export function token(): string | null {
  const params = new URLSearchParams(location.search);
  const t = params.get('token');
  if (t) {
    signIn(t);
    params.delete('token');
    history.replaceState(null, '', `${location.pathname}${params.size ? `?${params}` : ''}`);
    return t;
  }
  try { return sessionStorage.getItem(KEY); } catch { return null; }
}
export function signIn(t: string) {
  try { sessionStorage.setItem(KEY, t.trim()); } catch { /* storage blocked */ }
}
export function signOut() {
  try { sessionStorage.removeItem(KEY); } catch { /* storage blocked */ }
  // a person's session lives in a cookie the page cannot read: the server ends it
  fetch('/api/auth/signout', { method: 'POST', headers: { 'X-SF-Via': 'page' } }).catch(() => {});
}

// ---------- accounts: people sign in with a login and a password ----------

export type AuthState = z.infer<typeof P.AuthState>;
export type User = z.infer<typeof P.User>;
export const authState = () => call<AuthState>('GET', '/api/auth/state');
export const setup = (b: { code?: string; name: string; login: string; password: string }) => call<AuthState>('POST', '/api/auth/setup', b);
export const signInWith = (login: string, password: string) => call<AuthState>('POST', '/api/auth/signin', { login, password });
export const changePassword = (old: string, next: string) => call<{ ok: boolean }>('POST', '/api/auth/password', { old, next });
export const users = () => call<z.infer<typeof P.Users>>('GET', '/api/admin/users');
export const createUser = (b: { name: string; login: string; role: string; password: string; companies?: string[] }) => call<User>('POST', '/api/admin/users', b);
export const updateUser = (id: string, b: { name?: string; role?: string; disabled?: boolean; password?: string }) => call<User>('PATCH', `/api/admin/users/${encodeURIComponent(id)}`, b);
export const setMustLogin = (on: boolean) => call<{ mustLogin: boolean }>('PUT', '/api/admin/settings', { mustLogin: on });

export async function call<T>(method: string, path: string, json?: unknown): Promise<T> {
  const t = token();
  const res = await fetch(path, {
    method,
    headers: { 'X-SF-Via': 'page', ...(json !== undefined && { 'Content-Type': 'application/json' }), ...(t && { Authorization: `Bearer ${t}` }) },
    body: json !== undefined ? JSON.stringify(json) : undefined,
  });
  const text = await res.text();
  let body: unknown = null;
  try { body = text ? JSON.parse(text) : null; } catch { body = null; }
  if (!res.ok) {
    const b = body as { error?: string; errors?: string[] } | null;
    throw new ApiError(res.status, b?.error ?? `请求失败（${res.status}）`, b?.errors ?? []);
  }
  return body as T;
}

export const overview = () => call<Overview>('GET', '/api/admin');

/** One node of a company's plant breakdown (GET /api/pbs/{company}): company › plant › area › line › machine. */
export interface PBSNode {
  kind: 'company' | 'plant' | 'area' | 'line' | 'machine';
  /** the plant's or line's id, the area's code, the machine's tag (位号) */
  id: string;
  name: string;
  sub?: string;
  state?: string;
  fault?: string;
  machines: number;
  lines: number;
  /** how many machines under it are in each state now */
  states: Record<string, number>;
  children?: PBSNode[];
}
export const pbs = (c: string) => call<PBSNode>('GET', `/api/pbs/${encodeURIComponent(c)}`);
export const createCompany = (cfg: CompanyCfg | unknown) => call<CompanyCreated>('POST', '/api/admin/companies', cfg);

/** One part of a built company, picked to be changed: a plant, an area (by code), a line (L3) or a machine (by tag). */
export interface ScopeNode { kind: 'plant' | 'area' | 'line' | 'machine'; plant: string; area?: string; line?: string; asset?: string; single?: boolean }
export interface ScopeStation { id: string; key: string; name: string; label: string; code: string; cycle: number; warn: number; trip: number }
export interface ScopeLine { id: string; no: number; name: string; cfg: number; rep: number; area: string; speed: number; stations: ScopeStation[] }
export interface ScopePlant { id: string; name: string; industry: string; hall: string; areas: { code: string; name: string; note: string; index: number }[]; lines: ScopeLine[] }
export interface MachineKind { label: string; code: string; archetype: string; cycle: number; warn: number; trip: number; run: number }
/** A company config as the part editor works on it: each line with its own steps (objects). */
export interface ScopeModel {
  config: Record<string, any>; // eslint-disable-line @typescript-eslint/no-explicit-any
  routes: Record<string, Record<string, unknown[]>>;
  machines: Record<string, Record<string, MachineKind>>;
  plants: ScopePlant[];
}
export interface Scope { node: ScopeNode; title: string; path: string; plant: number; line: number; step: number; areaIndex: number; areaLines?: number[]; shared?: string; split?: string }
export interface ScopeView { scope: Scope; model: ScopeModel; base: string; versions: number; last?: string }
export interface TagChange { plant: string; from: string; to?: string; name: string; line: string; attached?: string[] }
export interface ScopeResult {
  title: string; shared?: string; split?: string; base: string; saved: boolean; config: Record<string, unknown>;
  preview: { changes: string[]; tags: TagChange[]; added: string[] };
}
export interface ScopeChange { op: 'set' | 'insert' | 'remove'; path: string; value?: unknown }
export type ScopeEvent = ComposeEvent | { kind: 'proposal'; result: ScopeResult } | { kind: 'refused'; text: string; result: string[] };

const scopePath = (c: string) => `/api/admin/companies/${encodeURIComponent(c)}`;
export const scope = (c: string, n: ScopeNode) =>
  call<ScopeView>('GET', `${scopePath(c)}/scope?${new URLSearchParams(Object.entries(n).filter(([, v]) => v) as [string, string][])}`);
export const scopePreview = (c: string, b: { node: ScopeNode; base: string; config?: unknown; changes?: ScopeChange[] }) =>
  call<ScopeResult>('POST', `${scopePath(c)}/scope/preview`, b);
export const scopeApply = (c: string, b: { node: ScopeNode; base: string; config?: unknown; changes?: ScopeChange[] }) =>
  call<ScopeResult>('POST', `${scopePath(c)}/scope/apply`, b);
/** The AI changes the part from a few words: steps, then each proposal that passed the check (nothing saved). */
export const scopeAI = (c: string, node: ScopeNode, brief: string, signal: AbortSignal, on: (ev: ScopeEvent) => void) =>
  stream(`${scopePath(c)}/scope/ai`, { node, brief }, signal, on);
export const versions = (c: string) => call<{ versions: number; last?: string }>('GET', `${scopePath(c)}/versions`);
/** Back to the config the company ran before its last change. */
export const undoCompany = (c: string) => call<Omit<ScopeView, 'scope'>>('POST', `${scopePath(c)}/undo`);

/** Where the part editor for a node is. */
export const scopeHref = (c: string, n: ScopeNode) =>
  `/admin/customers/${encodeURIComponent(c)}/scope?${new URLSearchParams(Object.entries(n).filter(([, v]) => v) as [string, string][])}`;
export const deleteCompany = (id: string) => call<{ ok: true }>('DELETE', `/api/admin/companies/${encodeURIComponent(id)}`);
export const industry = (id: string) => call<IndustryCfg>('GET', `/api/admin/industries/${encodeURIComponent(id)}`);
export const createIndustry = (cfg: unknown) => call<unknown>('POST', '/api/admin/industries', cfg);
export const accounts = () => call<Account[]>('GET', '/api/admin/tokens');
export const issue = (t: IssueToken) => call<IssuedToken>('POST', '/api/admin/tokens', t);
export const revoke = (key: string) => call<{ ok: true }>('DELETE', `/api/admin/tokens/${encodeURIComponent(key)}`);
export const activity = (company: string, before?: number) => {
  const q = new URLSearchParams({ limit: '100' });
  if (company) q.set('company', company);
  if (before) q.set('before', String(before));
  return call<AuditEntry[]>('GET', `/api/admin/audit?${q}`);
};

/** The scene architect: brief in, events out (server-sent), until it ends or signal aborts. */
export const compose = (brief: string, base: unknown, signal: AbortSignal, on: (ev: ComposeEvent) => void, kind: 'company' | 'industry' = 'company') =>
  stream('/api/admin/compose', { kind, brief, ...(base ? { base } : {}) }, signal, on);

/** The shape drawer: a description in, the attempts and then a checked drawing out (nothing saved). */
export const drawShape = (req: ShapeRequest, signal: AbortSignal, on: (ev: ShapeEvent) => void) => stream('/api/admin/shape', req, signal, on);
/** Keep a drawing in an industry pack: a machine kind's look or a product stage. */
export const saveShape = (industry: string, s: SaveShape) => call<unknown>('POST', `/api/admin/industries/${encodeURIComponent(industry)}/shape`, s);

/** What was drawn into a built-in industry pack on this installation (null when nothing). */
export const shapeOverlay = (industry: string) => call<ShapeOverlay | null>('GET', `/api/config/shapes/${encodeURIComponent(industry)}`);
/** Bring back the look a built-in pack ships with: one machine, one product stage, a whole product (no stage), or everything (no target). */
export const resetShape = (industry: string, what: { target?: 'machine' | 'product'; key?: string; stage?: string } = {}) => {
  const q = new URLSearchParams(Object.entries(what).filter(([, v]) => v) as [string, string][]);
  return call<unknown>('DELETE', `/api/admin/industries/${encodeURIComponent(industry)}/shape?${q}`);
};

/** The console agent: one turn of a conversation; changes come back as actions to confirm. */
export const agent = (conversation: string | null, text: string, signal: AbortSignal, on: (ev: ConsoleEvent) => void) =>
  stream('/api/admin/agent', { conversation: conversation ?? '', text }, signal, on);

/** Carry out an action (one the console agent proposed), as the signed-in person. */
export const doAction = (a: ConsoleAction) => call<unknown>('POST', '/api/admin/actions', a);
/** Turn a proposal down: nothing runs; the value report counts it. */
export const dismissAction = (a: ConsoleAction) => call<{ ok: true }>('POST', '/api/admin/actions/dismiss', a);

export const templates = () => call<TemplateSummary[]>('GET', '/api/admin/templates');
export const template = (source: TemplateSummary['source'], id: string) => call<Template>('GET', `/api/admin/templates/${source}/${encodeURIComponent(id)}`);
export const saveTemplate = (t: SaveTemplate) => call<TemplateSummary>('POST', '/api/admin/templates', t);
export const deleteTemplate = (id: string) => call<{ ok: true }>('DELETE', `/api/admin/templates/${encodeURIComponent(id)}`);
export const importTemplate = (t: unknown) => call<TemplateSummary>('POST', '/api/admin/templates/import', t);

const kbPath = (c: string) => `/api/knowledge/${encodeURIComponent(c)}`;
export const knowledge = (c: string) => call<KnowledgeOverview>('GET', kbPath(c));
export const knowledgeSearch = (c: string, q: string) => call<KnowledgeAnswer>('GET', `${kbPath(c)}/search?q=${encodeURIComponent(q)}&limit=8`);
export const knowledgeEntity = (c: string, name: string) => call<EntityAnswer>('GET', `${kbPath(c)}/entity?name=${encodeURIComponent(name)}`);
export const knowledgeGraph = (c: string) => call<KnowledgeGraph>('GET', `${kbPath(c)}/graph`);
export const rebuildKnowledge = (c: string) => call<{ docs: number }>('POST', `${kbPath(c)}/rebuild`);
export const ontology = (c: string) => call<Ontology>('GET', `${kbPath(c)}/ontology`);
export const ontologyInstances = (c: string, cls: string, relation = '', value = '') =>
  call<OntologyInstances>('GET', `${kbPath(c)}/ontology/instances?class=${encodeURIComponent(cls)}&relation=${encodeURIComponent(relation)}&value=${encodeURIComponent(value)}&limit=200`);
export const ontologyThing = (c: string, name: string) => call<OntologyThing>('GET', `${kbPath(c)}/ontology/thing?name=${encodeURIComponent(name)}`);
export const ontologyGraph = (c: string) => call<OntologyGraph>('GET', `${kbPath(c)}/ontology/graph`);
export const ontologySPARQL = (c: string, query: string) => call<SPARQLAnswer>('POST', `${kbPath(c)}/ontology/sparql`, { query });
export const ontologyExtractionSchema = (c: string, strict = true) =>
  call<Record<string, unknown>>('GET', `${kbPath(c)}/ontology/extraction-schema${strict ? '?strict=1' : ''}`);

// Knowledge harness (CortexDB v2.180+): GraphHealth, flow-scored paths, experience memory, conflicts,
// Dual-Graph workflows, and execution cost/governance audit.
export interface GraphHealthReport {
  now: string;
  window_days: number;
  healthy: boolean;
  alerts?: string[];
  growth?: { alert: boolean; producers?: { producer: string; added_30d: number; ratio?: number }[] };
  degree?: { alert: boolean; median_out: number; median_in: number; top_out?: { node_id: string; name?: string; degree: number }[]; top_in?: { node_id: string; name?: string; degree: number }[] };
  ontology_coverage?: { schema_id: string; declared_object_types: number; populated_object_types: number; declared_link_types: number; populated_link_types: number; coverage_ratio: number };
  freshness?: { live_nodes: number; median_age_hours: number; max_age_hours: number };
  recall_latency?: { sample_count: number; p50_ms: number; p95_ms: number; p99_ms: number };
}
export interface RetrievedPath {
  from: string; to: string; hops: number; score: number; sentence: string;
  edges?: { from: string; to: string; relation: string }[];
}
export interface SearchPathsResponse {
  seeds?: { name: string; node_id: string }[];
  unresolved?: string[];
  paths: RetrievedPath[];
  truncated?: boolean;
  expansions: number;
}
export interface AgentExperience {
  id?: string;
  task_type: string;
  action_taken: string;
  context_summary?: string;
  outcome: string;
  lesson: string;
  confidence?: number;
  provenance?: string;
  created_at?: string;
  score?: number;
}
export interface ExperienceRecallResponse { experiences: AgentExperience[] }
export interface MemoryConflictFinding {
  pair_key: string; review_id?: string; old_memory_id: string; new_memory_id: string;
  old_excerpt: string; new_excerpt: string; source: string;
  shared_entities?: string[]; relation_type?: string; score?: number;
  verdict?: string; recommendation?: string; reason?: string; raised?: boolean;
}
export interface MemoryConflictsScanResponse {
  scanned_memories: number; candidates_single_valued: number; candidates_shared_entities: number; candidates_similarity: number;
  judge_calls: number; raised: number; skipped_decided: number; dry_run?: boolean; judge_wired: boolean;
  findings: MemoryConflictFinding[];
}
export interface ExecutionCostGroup {
  name?: string; kind?: string; model_id?: string; calls: number; succeeded: number; failed: number;
  success_rate: number; total_tokens: number; total_cost_usd: number; cost_per_success_usd: number;
  avg_latency_ms: number; p50_latency_ms: number; p95_latency_ms: number;
}
export interface ExecutionCostStatsResponse {
  runs_inspected: number; total_calls: number; succeeded_calls: number; failed_calls: number;
  success_rate: number; total_tokens: number; total_cost_usd: number; cost_per_success_usd: number;
  total_escalations?: number; escalation_rate?: number;
  groups: ExecutionCostGroup[];
}
export interface ExecutionAuditRecord {
  run_id: string; step_id: string; kind: string; name: string; status: string;
  model_id?: string; access_role?: string; data_sources?: string[];
  pii_accessed: boolean; human_review_required: boolean; retention_policy?: string;
  tokens?: number; cost_usd?: number; started_at?: string;
}
export interface ExecutionAuditResponse { count: number; records: ExecutionAuditRecord[] }
export interface WorkflowInstanceSummary {
  id: string; definition_id: string; definition_version: number; status: string;
  revision: number; error?: string; created_at: string; updated_at: string;
}
export interface WorkflowNodeState {
  id: string; kind?: string; name?: string; state: string; attempts: number;
  waiting?: string; output?: Record<string, unknown>; error?: string;
  branch?: string; passed?: boolean; reworks?: number;
}
export interface WorkflowInstance {
  id: string; definition_id: string; definition_version: number; status: string;
  revision: number; input?: Record<string, unknown>; error?: string;
  nodes: WorkflowNodeState[]; run_id: string; created_at: string; updated_at: string;
}
export interface CapabilityRecord {
  node_id: string; name: string; version: number; kind: string; effect: string;
  description?: string; operates_on?: string[]; cluster?: string; data_trust?: string;
  inputs?: Record<string, string>; outputs?: Record<string, string>; requires_approval?: boolean;
}
export interface DualGraphTemplateSummary { name: string; description?: string }
export interface DualGraphOverview {
  templates: DualGraphTemplateSummary[];
  factory_flows: string[];
  instances: WorkflowInstanceSummary[];
  capabilities: CapabilityRecord[];
  composites?: { name?: string; tools?: string[]; score?: number }[];
  cost_stats?: ExecutionCostStatsResponse;
}
export interface CapabilityChainStep {
  step: number; tool: string; version: number; cluster?: string; trust_score: number;
  requires_approval: boolean; inputs?: Record<string, string>; outputs?: Record<string, string>;
  bindings?: Record<string, string>;
}
export interface CapabilityPlanChainResponse {
  found: boolean; target_tool?: string; target_type?: string;
  steps: CapabilityChainStep[]; missing_types?: string[]; avg_trust_score?: number;
}

export const knowledgeHealth = (c: string) => call<GraphHealthReport>('GET', `${kbPath(c)}/health`);
export const knowledgePaths = (c: string, names: string[], maxDepth = 4, maxPaths = 10) =>
  call<SearchPathsResponse>('GET', `${kbPath(c)}/paths?names=${encodeURIComponent(names.join(','))}&max_depth=${maxDepth}&max_paths=${maxPaths}&scoring_mode=flow`);
export const knowledgeExperiences = (c: string, q = '', taskType = '', limit = 20) => {
  const qs = new URLSearchParams({ limit: String(limit) });
  if (q.trim()) qs.set('q', q.trim());
  if (taskType.trim()) qs.set('task_type', taskType.trim());
  return call<ExperienceRecallResponse>('GET', `${kbPath(c)}/experiences?${qs}`);
};
export const saveKnowledgeExperience = (c: string, exp: AgentExperience) =>
  call<AgentExperience>('POST', `${kbPath(c)}/experiences`, exp);
export const knowledgeConflictsScan = (c: string, dryRun = true) =>
  call<MemoryConflictsScanResponse>('POST', `${kbPath(c)}/conflicts/scan`, { dry_run: dryRun });
export const knowledgeExecutionStats = (c: string, limit = 100) =>
  call<ExecutionCostStatsResponse>('GET', `${kbPath(c)}/executions/stats?limit=${limit}`);
export const knowledgeExecutionAudit = (c: string, limit = 50) =>
  call<ExecutionAuditResponse>('GET', `${kbPath(c)}/executions/audit?limit=${limit}`);
export const workflows = (c: string) => call<DualGraphOverview>('GET', `${kbPath(c)}/workflows`);
export const installWorkflow = (c: string, template = 'factory') =>
  call<{ template: string; workflow_id: string; policy_name?: string }>('POST', `${kbPath(c)}/workflows/install`, { template });
export const runWorkflow = (c: string, workflow: string, input: Record<string, unknown>) =>
  call<WorkflowInstance>('POST', `${kbPath(c)}/workflows/run`, { workflow, input });
export const workflowInstance = (c: string, id: string) =>
  call<WorkflowInstance>('GET', `${kbPath(c)}/workflows/${encodeURIComponent(id)}`);
export const forkWorkflow = (c: string, req: { source_instance_id: string; from_node_id: string; reason?: string; input_overrides?: Record<string, unknown> }) =>
  call<WorkflowInstance>('POST', `${kbPath(c)}/workflows/fork`, req);
export const planToolChain = (c: string, req: { target_tool?: string; target_type?: string; available_types?: string[]; max_depth?: number; exclude_approval_required?: boolean }) =>
  call<CapabilityPlanChainResponse>('POST', `${kbPath(c)}/workflows/plan-chain`, req);

async function stream<E>(path: string, body: unknown, signal: AbortSignal, on: (ev: E) => void) {
  const t = token();
  const res = await fetch(path, {
    method: 'POST', signal,
    headers: { 'Content-Type': 'application/json', ...(t && { Authorization: `Bearer ${t}` }) },
    body: JSON.stringify(body),
  });
  if (!res.ok || !res.body) {
    let msg = `请求失败（${res.status}）`;
    try { msg = (await res.json()).error ?? msg; } catch { /* not JSON */ }
    throw new ApiError(res.status, msg);
  }
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let buf = '';
  const flush = (chunk: string) => {
    const data = chunk.split('\n').filter((l) => l.startsWith('data:')).map((l) => l.slice(5).trim()).join('\n');
    if (data) try { on(JSON.parse(data) as E); } catch { /* partial */ }
  };
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buf += dec.decode(value, { stream: true }).replace(/\r\n/g, '\n');
    let i: number;
    while ((i = buf.indexOf('\n\n')) >= 0) {
      flush(buf.slice(0, i));
      buf = buf.slice(i + 2);
    }
  }
  if (buf.trim()) flush(buf);
}

/** A company's assistants and documents (the twin's own API), for the customer page. */
const erpPath = (c: string) => `/api/admin/erp/${encodeURIComponent(c)}`;
const ordersPath = (c: string) => `/api/erp/${encodeURIComponent(c)}/orders`;
export const erp = (c: string) => call<ERPOverview>('GET', erpPath(c));
export const setERP = (c: string, cfg: ERPConfig) => call<{ ok: true; secret?: string }>('PUT', erpPath(c), cfg);
export const pullERP = (c: string, dry: boolean) => call<PullResult>('POST', `${erpPath(c)}/pull${dry ? '?dry=1' : ''}`);
export const rotateERPSecret = (c: string) => call<{ secret: string }>('POST', `${erpPath(c)}/secret`);
export const orders = (c: string, status: string[] = [], q = '') =>
  call<Order[]>('GET', `${ordersPath(c)}?status=${status.join(',')}&q=${encodeURIComponent(q)}`);
export const order = (c: string, no: string) => call<Order>('GET', `${ordersPath(c)}/${encodeURIComponent(no)}`);
export const sendOrders = (c: string, list: OrderInput[]) => call<OrderResults>('POST', ordersPath(c), list);
export const cancelOrder = (c: string, no: string) => call<Order>('DELETE', `${ordersPath(c)}/${encodeURIComponent(no)}`);

const calibPath = (c: string) => `/api/admin/calib/${encodeURIComponent(c)}`;
export const calibration = (c: string) => call<CalibMachine[]>('GET', calibPath(c));
export const fitCalibration = (c: string, machines: string[], hours: number) => call<CalibMachine[]>('POST', `${calibPath(c)}/fit`, { machines, hours });
export const applyCalibration = (c: string, machines: string[]) => call<CalibOutcomes>('POST', `${calibPath(c)}/apply`, { machines });
export const revertCalibration = (c: string, machines: string[]) => call<CalibOutcomes>('POST', `${calibPath(c)}/revert`, { machines });
export const residuals = (c: string, machine: string, field: string, from: number, step: number) =>
  call<ResidualPoint[]>('GET', `/api/calib/${encodeURIComponent(c)}/residuals?machine=${encodeURIComponent(machine)}&field=${field}&from=${from}&step=${step}`);
const guardPath = (c: string) => `/api/guard/${encodeURIComponent(c)}`;
export const guard = (c: string) => call<GuardOverview>('GET', guardPath(c));
export const setGuard = (c: string, s: GuardSettings) => call<GuardOverview>('PUT', guardPath(c), s);
export const commandRequests = (c: string, status = '') => call<CommandRequest[]>('GET', `${guardPath(c)}/requests?status=${status}`);
export const approveCommand = (c: string, id: string) => call<CommandRequest>('POST', `${guardPath(c)}/requests/${encodeURIComponent(id)}/approve`);
export const denyCommand = (c: string, id: string, reason: string) => call<CommandRequest>('POST', `${guardPath(c)}/requests/${encodeURIComponent(id)}/deny`, { reason });
const devicesPath = (c: string) => `/api/admin/devices/${encodeURIComponent(c)}`;
export const devices = (c: string) => call<BrokerDevices>('GET', devicesPath(c));
export const addDevice = (c: string, d: RegisterDevice) => call<DeviceCredential>('POST', devicesPath(c), d);
export const renewDevice = (c: string, id: string) => call<DeviceCredential>('POST', `${devicesPath(c)}/${encodeURIComponent(id)}/renew`);
export const revokeDevice = (c: string, id: string) => call<BrokerDevice>('DELETE', `${devicesPath(c)}/${encodeURIComponent(id)}`);

const checksPath = (c: string) => `/api/checks/${encodeURIComponent(c)}`;
export const checks = (c: string) => call<ChecksOverview>('GET', checksPath(c));
export const checkTemplates = (c: string) => call<CheckForm[]>('GET', `${checksPath(c)}/templates`);
export const saveCheckForm = (c: string, f: CheckForm) => call<CheckForm>('POST', `${checksPath(c)}/forms`, f);
export const deleteCheckForm = (c: string, id: string) => call<{ ok: boolean }>('DELETE', `${checksPath(c)}/forms/${encodeURIComponent(id)}`);
export const checkSubmissions = (c: string, q: URLSearchParams) => call<CheckSubmission[]>('GET', `${checksPath(c)}/submissions?${q}`);

async function fetchBlob(path: string): Promise<Blob> {
  const t = token();
  const res = await fetch(path, { headers: t ? { Authorization: `Bearer ${t}` } : {} });
  if (!res.ok) {
    const b = await res.json().catch(() => null) as { error?: string } | null;
    throw new ApiError(res.status, b?.error ?? `下载失败（${res.status}）`);
  }
  return res.blob();
}
/** What was filled in that q picks, as a CSV file the browser saves. */
export async function downloadChecks(c: string, q: URLSearchParams, name: string) {
  const qq = new URLSearchParams(q);
  qq.set('format', 'csv');
  qq.delete('limit');
  const url = URL.createObjectURL(await fetchBlob(`${checksPath(c)}/submissions?${qq}`));
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}
/** A photo taken with a submission, as a URL an <img> can show. */
export const checkPhoto = async (c: string, id: string) => URL.createObjectURL(await fetchBlob(`${checksPath(c)}/photos/${encodeURIComponent(id)}`));

export type ValueReport = z.infer<typeof P.ValueReport>;
export type ValueFigure = z.infer<typeof P.ValueFigure>;
export type ValueSection = z.infer<typeof P.ValueSection>;
export type ValueWeek = z.infer<typeof P.ValueWeek>;
export type PlanResult = z.infer<typeof P.PlanResult>;
/** A report's span: days back from now, or a first and last day (both included). */
export type ValuePeriod = { days: number } | { from: string; to: string };
const valueQuery = (p: ValuePeriod) => new URLSearchParams('days' in p ? { days: String(p.days) } : p);
export const value = (c: string, p: ValuePeriod) => call<ValueReport>('GET', `/api/value/${encodeURIComponent(c)}?${valueQuery(p)}`);

/** Saves the report as CSV, for a spreadsheet. */
export async function downloadValue(c: string, p: ValuePeriod) {
  const t = token();
  const q = valueQuery(p);
  q.set('format', 'csv');
  const res = await fetch(`/api/value/${encodeURIComponent(c)}?${q}`, { headers: t ? { Authorization: `Bearer ${t}` } : {} });
  if (!res.ok) {
    const b = await res.json().catch(() => null) as { error?: string } | null;
    throw new ApiError(res.status, b?.error ?? `导出失败（${res.status}）`);
  }
  const name = /filename="([^"]+)"/.exec(res.headers.get('Content-Disposition') ?? '')?.[1] ?? `value-${c}.csv`;
  const url = URL.createObjectURL(await res.blob());
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}
export const anomalies = (c: string) => call<AnomalyReport>('GET', `/api/anomalies/${encodeURIComponent(c)}`);
export const resetBaseline = (c: string, machines: string[]) => call<AnomalyResetResult>('POST', `/api/admin/anomalies/${encodeURIComponent(c)}/reset`, { machines });

export const assistants = (c: string) => call<z.infer<typeof P.Assistants>>('GET', `/api/agents/${encodeURIComponent(c)}`);
export type Doc = z.infer<typeof P.Doc>;
export type DocVersion = z.infer<typeof P.DocVersion>;
export type UploadResult = z.infer<typeof P.UploadResults>[number];
const libPath = (c: string) => `/api/library/${encodeURIComponent(c)}`;
export const docs = (c: string) => call<Doc[]>('GET', `${libPath(c)}/docs`);
export const docVersions = (c: string, id: string) => call<DocVersion[]>('GET', `${libPath(c)}/docs/${encodeURIComponent(id)}/versions`);
export const deleteDoc = (c: string, id: string) => call<{ ok: true }>('DELETE', `${libPath(c)}/docs/${encodeURIComponent(id)}`);

/** Where one document of the library stands in Athanor. */
export interface GovernedDoc {
  id: string; title: string; version: number; state: 'running' | 'held' | 'loaded' | 'failed';
  job?: string; prev_job?: string;
  error?: string; entities?: number; relations?: number; updated: string;
}
export type Governance = { enabled: false } | { enabled: true; vocabulary: string; docs: GovernedDoc[] };
export const governance = (c: string) => call<Governance>('GET', `${libPath(c)}/governance`);
export interface GovernanceDiff {
  base_job: string; head_job: string;
  summary: { added_entities: number; removed_entities: number; changed_entities: number; added_relations: number; removed_relations: number };
  added_entities: { id: string; type: string; name: string }[];
  removed_entities: { id: string; type: string; name: string }[];
  changed_entities: { id: string; type: string; name: string; changes: { field: string; before?: unknown; after?: unknown }[] }[];
  added_relations: { type: string; from: string; to: string }[];
  removed_relations: { type: string; from: string; to: string }[];
}
export const governanceDiff = (c: string, docId: string) =>
  call<GovernanceDiff>('GET', `${libPath(c)}/governance/diff/${encodeURIComponent(docId)}`);

// Data pipelines: per-company database CDC sync (realtime / scheduled poll) & time-series automation.
export type CDCMaskAction = 'keep' | 'mask' | 'hash' | 'redact' | 'generalize' | 'pseudonymize' | 'drop';
export interface CDCColumnRule {
  table: string; column: string; pii_kind?: string; sensitivity?: number;
  action: CDCMaskAction; reason?: string; source?: string;
}
export interface CDCMaskingPlan {
  columns: CDCColumnRule[]; signed_by?: string; signed_at?: string;
}
export interface CDCView {
  id: string; name: string; enabled: boolean; running: boolean;
  driver: 'postgres' | 'mysql' | 'sqlite'; mode: 'realtime' | 'poll';
  source: string; schema?: string; tables?: string[];
  publication?: string; slot?: string; server_id?: number;
  every_minutes?: number; batch_size?: number;
  plan?: CDCMaskingPlan; signed: boolean;
  checkpoint?: { Cursor?: string; Position?: string };
  events_total: number; last_sync_at?: string; last_event_at?: string; last_error?: string; updated_at: string;
}
export interface CDCInput {
  id?: string; name: string; driver: 'postgres' | 'mysql' | 'sqlite'; mode: 'realtime' | 'poll';
  dsn?: string; schema?: string; tables?: string[]; publication?: string; slot?: string; every_minutes?: number;
}
export type WebhookFormat = 'generic' | 'wecom' | 'dingtalk' | 'feishu';
export interface WebhookView {
  enabled: boolean; url: string; format: WebhookFormat;
  on_trigger: boolean; on_digest: boolean; on_guard_pending: boolean;
  has_secret: boolean; last_sent_at?: string; last_error?: string;
  sent_count: number; failed_count: number;
}
export interface WebhookInput {
  enabled: boolean; url: string; format: WebhookFormat; secret?: string;
  on_trigger: boolean; on_digest: boolean; on_guard_pending: boolean;
}
export interface ImportedTableInfo {
  name: string; row_count?: number; columns?: { name: string; type?: string }[];
}
export interface SQLQueryResult {
  columns: string[]; rows: Record<string, unknown>[] | unknown[][]; count?: number;
}
export interface SeriesPolicy {
  digest: { enabled: boolean; every_minutes: number; window_hours: number; write_to_kb: boolean; last_run_at?: string; last_summary?: string; last_error?: string };
  trigger: { enabled: boolean; on_anomaly: boolean; on_violation: boolean; cooldown_minutes: number; auto_triage: boolean };
}
export interface SeriesRun {
  id: string; at: string; window_hours: number; machines: number; stop_minutes: number;
  anomalies: number; violations: number; knowledge_id?: string; summary: string; error?: string;
}
export interface TriggerEvent {
  id: string; at: string; kind: string; plant: string; asset: string; symptom: string;
  action: string; workflow_id?: string; matched_experiences?: number; summary?: string; error?: string;
}
export interface PipelinesOverview {
  cdc: CDCView[]; series: SeriesPolicy; series_runs: SeriesRun[]; events: TriggerEvent[];
  webhook?: WebhookView;
}

const pipePath = (c: string) => `/api/pipelines/${encodeURIComponent(c)}`;
export const pipelines = (c: string) => call<PipelinesOverview>('GET', pipePath(c));
export const saveCDC = (c: string, inData: CDCInput) => call<CDCView>('POST', `${pipePath(c)}/cdc`, inData);
export const deleteCDC = (c: string, id: string) => call<{ ok: boolean }>('DELETE', `${pipePath(c)}/cdc/${encodeURIComponent(id)}`);
export const introspectCDC = (c: string, id: string) => call<CDCView>('POST', `${pipePath(c)}/cdc/${encodeURIComponent(id)}/introspect`);
export const amendCDCPlan = (c: string, id: string, changes: { table: string; column: string; action: CDCMaskAction; reason?: string }[]) =>
  call<CDCView>('PATCH', `${pipePath(c)}/cdc/${encodeURIComponent(id)}/plan`, { changes });
export const signCDCPlan = (c: string, id: string) => call<CDCView>('POST', `${pipePath(c)}/cdc/${encodeURIComponent(id)}/sign`);
export const startCDC = (c: string, id: string) => call<CDCView>('POST', `${pipePath(c)}/cdc/${encodeURIComponent(id)}/start`);
export const stopCDC = (c: string, id: string) => call<CDCView>('POST', `${pipePath(c)}/cdc/${encodeURIComponent(id)}/stop`);
export const syncCDC = (c: string, id: string) => call<CDCView>('POST', `${pipePath(c)}/cdc/${encodeURIComponent(id)}/sync`);
export const cdcTables = async (c: string): Promise<ImportedTableInfo[]> => {
  const res = await call<ImportedTableInfo[] | { tables?: ImportedTableInfo[] }>('GET', `${pipePath(c)}/tables`);
  return Array.isArray(res) ? res : (res?.tables ?? []);
};
export const cdcQuerySQL = (c: string, sql: string, limit = 100) =>
  call<SQLQueryResult>('POST', `${pipePath(c)}/tables/query`, { sql, limit });
export const saveWebhook = (c: string, input: WebhookInput) => call<WebhookView>('PUT', `${pipePath(c)}/webhook`, input);
export const testWebhook = (c: string) => call<{ ok?: boolean; error?: string }>('POST', `${pipePath(c)}/webhook/test`);
export const saveSeriesPolicy = (c: string, pol: SeriesPolicy) => call<SeriesPolicy>('PUT', `${pipePath(c)}/series`, pol);
export const runSeriesDigest = (c: string) => call<SeriesRun>('POST', `${pipePath(c)}/series/digest`);

export type ERPAction = 'keep' | 'mask' | 'hash' | 'redact' | 'generalize' | 'pseudonymize' | 'drop';
export interface ERPColumn {
  table: string; column: string; type?: string; kind?: string; sensitivity: number;
  action: ERPAction; reason?: string; by?: string; enters?: string;
}
export interface ERPPlan {
  id: string; state: 'draft' | 'signed' | 'superseded'; hash: string; source: string;
  signedBy?: string; signedAt?: string; columns: ERPColumn[];
}
export interface ERPRun {
  id: string; rows: number; facts: number; retracted?: number; drift?: string[]; gone?: string[];
  errors?: string[]; started: string; ended: string; dryRun?: boolean;
}
export interface ERPStatus {
  connected: boolean; driver?: 'postgres' | 'mysql'; schema?: string; every?: number;
  plan?: ERPPlan; signed?: string; runs?: ERPRun[]; lastError?: string;
}
export interface ERPChange { table: string; column: string; action: ERPAction; reason?: string }
export const erpdb = (c: string) => call<ERPStatus>('GET', `${libPath(c)}/erpdb`);
export const connectERP = (c: string, driver: string, dsn: string, schema: string) => call<ERPStatus>('POST', `${libPath(c)}/erpdb`, { driver, dsn, schema });
export const amendERP = (c: string, changes: ERPChange[]) => call<ERPStatus>('PATCH', `${libPath(c)}/erpdb/plan`, { changes });
export const signERP = (c: string, hash: string) => call<ERPStatus>('POST', `${libPath(c)}/erpdb/sign`, { hash });
export const runERP = (c: string, dry = false) => call<ERPRun>('POST', `${libPath(c)}/erpdb/run`, { dry });
export const everyERP = (c: string, minutes: number) => call<ERPStatus>('PUT', `${libPath(c)}/erpdb/every`, { minutes });
export const disconnectERP = (c: string) => call<{ ok: boolean }>('DELETE', `${libPath(c)}/erpdb`);

/** Uploads one file to the library, reporting how much of it has gone (0–1). */
export function uploadDoc(c: string, file: File, onProgress: (f: number) => void, signal?: AbortSignal): Promise<UploadResult> {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open('POST', `${libPath(c)}/files`);
    const t = token();
    if (t) x.setRequestHeader('Authorization', `Bearer ${t}`);
    x.setRequestHeader('X-SF-Via', 'page');
    x.upload.onprogress = (e) => { if (e.lengthComputable) onProgress(e.loaded / e.total); };
    x.onload = () => {
      let body: unknown = null;
      try { body = JSON.parse(x.responseText); } catch { /* not JSON */ }
      if (x.status >= 300) {
        reject(new ApiError(x.status, (body as { error?: string } | null)?.error ?? `上传失败（${x.status}）`));
        return;
      }
      resolve((body as UploadResult[])[0]);
    };
    x.onerror = () => reject(new ApiError(0, '连不上服务器'));
    x.onabort = () => reject(new ApiError(0, '已取消'));
    signal?.addEventListener('abort', () => x.abort());
    const form = new FormData();
    form.append('file', file, file.name);
    x.send(form);
  });
}

/** Saves a document's original file (a version of it, or the current one). */
export async function downloadDoc(c: string, id: string, name: string, version?: number) {
  const t = token();
  const res = await fetch(`${libPath(c)}/docs/${encodeURIComponent(id)}/file${version ? `?version=${version}` : ''}`, { headers: t ? { Authorization: `Bearer ${t}` } : {} });
  if (!res.ok) {
    const b = await res.json().catch(() => null) as { error?: string } | null;
    throw new ApiError(res.status, b?.error ?? `下载失败（${res.status}）`);
  }
  const url = URL.createObjectURL(await res.blob());
  const a = document.createElement('a');
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

/** The files the library reads, for pickers. */
export const DOC_ACCEPT = '.pdf,.docx,.xlsx,.xlsm,.csv,.md,.markdown,.txt';
export const health = () => call<z.infer<typeof P.Health>>('GET', '/api/health');

export const ROLE_LABEL: Record<Role, string> = { visitor: '访客', member: '成员', inspector: '质检员', operator: '操作员', admin: '管理员', erp: 'ERP 接口', reporter: '桌态上报（已停用）' };
export const ROLE_NOTE: Record<Exclude<Role, 'visitor' | 'reporter'>, string> = {
  member: '看数据，让助手记笔记、登记工单',
  inspector: '再加：填点检和首件检验；不能操作设备',
  operator: '再加：下发设备指令、调全厂倍速、采纳经营建议',
  admin: '再加：搭场景、管资料和助手、发令牌',
  erp: '给 ERP 之类的系统用：只能发、查、撤这家公司的生产工单，别的都做不了',
};

// 运行状况: the server's own vitals and the browsers watching the twin (GET /api/admin/health)
export interface HealthSample { at: string; cpu: number; rss: number; heap: number; stepMs: number; goroutines: number; viewers: number; devices: number; modelCalls: number }
export interface HealthWarning { level: 'bad' | 'watch'; text: string; hint: string }
export interface BrowserReport { id: string; fps: number; heapMB: number; width: number; height: number; dpr: number; calls: number; triangles: number; mobile: boolean; company: string; at: string }
export interface Health {
  now: string; version: string; started: string;
  host: { cpus: number; os: string; memTotal: number; memFree: number };
  process: { cpu: number; cpuMax: number; cpuHour: number; rss: number; heap: number; goroutines: number };
  engine: { stepMs: number; stepMaxMs: number; budgetMs: number; machines: number; plants: { company: string; name: string; plant: string; lines: number; machines: number; viewers: number }[] };
  viewers: number; devices: number;
  disk: { total: number; parts: { name: string; bytes: number }[] | null; free: number; size: number };
  model: { configured: boolean; name?: string; callsHour?: number; callsMinute?: number };
  browsers: { count: number; medianFps: number; medianHeapMB: number; mobile: number; slow: BrowserReport[] };
  samples: HealthSample[];
  warnings: HealthWarning[];
}
export const vitals = () => call<Health>('GET', '/api/admin/health');
