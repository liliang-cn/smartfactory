// Shared constants, small pure helpers, and persistence types for PlantSim and its sub-modules.
import type { MachineCfg } from '@/config/schema';
import type { PlantState } from '@/protocol/sfp';
import type { Depot } from './depot';
import type { Venue } from './venue';
import type { Asset, AssetState, AssetType, Delivery, Job, Later, Line, LiveValues, Lot, MachineSpec, Product, TypeSpec } from './types';

export const AMBIENT = 22;

/** Behaviour of the equipment every plant has, by convention. */
export const BUILTIN: Partial<Record<AssetType, TypeSpec>> = {
  conveyor: { label: '输送线', idleRise: 4, runRise: 14, warn: 50, trip: 60, pIdle: 0.3, pRun: 3.2, vib: 0.9, faults: ['皮带打滑', '驱动电机过流'] },
  agv: { label: 'AGV 小车', pIdle: 0.15, pRun: 1.8, faults: ['激光雷达检测到障碍', '导航磁条丢失', '驱动轮过流'] },
  truck: { label: '货车', faults: ['车门传感器异常', '司机未签到'] },
  buffer: { label: '上料缓存' },
  outfeed: { label: '成品托盘' },
  warehouse: { label: '立体仓库' },
  fgzone: { label: '成品库' },
  table: { label: '餐桌' },
};

export const machineSpec = (m: MachineCfg): MachineSpec => ({
  label: m.label, idleRise: m.thermal.idle, runRise: m.thermal.run, warn: m.thermal.warn, trip: m.thermal.trip, tau: m.thermal.tau, wear: m.thermal.wear,
  pIdle: m.power.idle, pRun: m.power.run, vib: m.vibration, faults: m.faults,
});

export const isMachineSpec = (s: TypeSpec | undefined): s is MachineSpec => s?.runRise !== undefined;

/**
 * A machine that runs below ambient (a fridge, a cold room): it does not trip on temperature, and
 * a broken one is repaired without waiting for it to cool (stopped, it only warms up).
 */
export const cools = (s: TypeSpec | undefined) => (s?.runRise ?? 0) < 0;

export const HIST_LEN = 240;
/** How long a value from equipment stays authoritative after it arrives. */
export const LIVE_TTL_MS = 20_000;

/** Live field values of an asset if its equipment reported recently. */
export const liveFields = (a: Asset): LiveValues['f'] | null =>
  a.live && Date.now() - a.live.at < LIVE_TTL_MS ? a.live.f : null;

export const truthy = (v: unknown) => v === true || v === 1 || (typeof v === 'string' && /^(1|true|on|yes|run|running)$/i.test(v));
export const falsy = (v: unknown) => v === false || v === 0 || (typeof v === 'string' && /^(0|false|off|no|stop|stopped|)$/i.test(v));
export const hhmm = (sec: number) => {
  const m = Math.floor(sec / 60) % 1440;
  return `${String(Math.floor(m / 60)).padStart(2, '0')}:${String(m % 60).padStart(2, '0')}`;
};
export const r2 = (v: number) => Math.round(v * 100) / 100;
export const rand = (a: number, b: number) => a + Math.random() * (b - a);
export const clamp = (v: number, a: number, b: number) => Math.max(a, Math.min(b, v));
export const pick = <T,>(arr: T[]) => arr[Math.floor(Math.random() * arr.length)];
export const ema = (dt: number, tau: number) => 1 - Math.exp(-dt / tau);

export const STATE_LABEL: Record<AssetState, string> = {
  running: '运行', idle: '待料', blocked: '阻塞', stopped: '停机', fault: '故障', maint: '维护', changeover: '换模',
  moving: '行驶', waiting: '等待', handling: '装卸', away: '在途', ok: '正常', empty: '缺料', low: '低位', full: '满载',
  free: '空闲', occupied: '有客', reserved: '已预订', cleaning: '清台',
};

/** One of several by their `share` (weight). */
export function pickShare<T extends { share?: number }>(xs: T[]): T | undefined {
  if (!xs.length) return undefined;
  let r = Math.random() * xs.reduce((s, x) => s + (x.share ?? 1), 0);
  return xs.find((x) => (r -= x.share ?? 1) <= 0) ?? xs[xs.length - 1];
}

/**
 * Seconds of finished parts output and OEE are counted over: the last hour, or four cycles of the
 * slowest machine where one part takes hours (an open-die shaft), so a single part does not swing it.
 */
export function countSpan(line: Line) {
  return Math.max(3600, 4 * Math.max(...line.stations.map((s) => s.cycle)));
}

/** Scheduled inbound material delivery metadata kept by PlantSim. */
export interface InboundDelivery {
  due: number;
  at: number;
  load: number;
  supplier: string;
  late: boolean;
}

/** A plant as written to disk by the server. */
export interface SavedPlant {
  fp: string;
  state: PlantState;
  /** completion times within each line's counting window, in layout order */
  done: number[][];
  /** the windows they were kept for, in seconds (an hour when missing) */
  spans?: number[];
  meas: [string, number[]][];
  repair: [string, number][];
  /** tools out for reconditioning: [inventory key, elapsed when back] */
  recond?: [string, number, number?][];
  /** shipments on their way, complaints still to come */
  later?: Later[];
  /** each line's steel heat, work order and planning state, in layout order */
  lines?: { lot?: Lot; job?: Job; last?: Job; pmWeek?: number; planEff?: number; pauses?: [number, number | null][]; shiftMark?: { good: number; scrap: number }; noJobUntil?: number }[];
  /** what each unit on each line carries besides its place (its material lot, flaw, group …), in layout and line order */
  wip?: Partial<Product>[][];
  /** guests at the door, delivery orders, the business day, the weather; places' clearing times */
  venue?: { queue: Venue['queue']; orders: Venue['orders']; counter: number[]; day: Venue['day']; rain: boolean; clear: [string, number][] };
  /** a depot's store, samples, delivery record and next departures */
  depot?: { batches: Depot['batches']; samples: Depot['samples']; otif: boolean[]; wasted: number; wastedDay: number; next: Record<string, number> };
  incoming?: Delivery[];
  inbound?: InboundDelivery;
  rhythm?: { shift: string; handoverUntil: number; pause: string; pauseUntil: number; paused: string[]; cold: [number, number]; costToday: number; today: number };
  /** the last purchase / shipment / complaint number */
  seq?: number;
}
