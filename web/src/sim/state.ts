// Plant snapshot, wire replication (SFP/1 PlantState), and persistence save/restore.
import type { PlantState, ProductTuple } from '@/protocol/sfp';
import { kpiValues } from './kpis';
import type { PlantSim } from './plant';
import type { Asset, InventoryState, Job, Later, Line, Product } from './types';
import { countSpan, hhmm, liveFields, r2, type SavedPlant } from './util';
import { reported } from './venue';

export interface StateHost {
  getAlarmSeq(): number;
  setAlarmSeq(v: number): void;
  getRaised(): Set<string>;
  setRaised(v: Set<string>): void;
  getRepairs(): [string, number, number?][];
  setRepairs(v: [string, number, number?][]): void;
  getLater(): Later[];
  setLater(v: Later[]): void;
  getSeq(): number;
  setSeq(v: number): void;
  getToday(): number;
  setToday(v: number): void;
  pretendDone(line: Line, from: number, to: number): void;
  deliveryLoad(every: number): number;
  inv(key: string): InventoryState | undefined;
}

/** A compact picture of the plant for the server (MCP tools read it). */
export function buildSnapshot(sim: PlantSim) {
  const k = sim.kpis();
  const L = sim.layout;
  const areaName = new Map(L.areas.map((a) => [a.code, a.name]));
  return {
    id: L.id, name: L.name, hall: L.hall, unit: L.unit,
    areas: L.areas.map((a) => ({ code: a.code, name: a.name, lines: a.lines })),
    kpis: {
      oee: r2(k.oee), avail: r2(k.avail), perf: r2(k.perf), quality: r2(k.quality),
      throughputPerHour: r2(k.tp), good: k.good, scrap: k.scrap, powerKW: r2(k.power), energyKWh: r2(k.energy), clock: hhmm(sim.clock),
      // share of the stations whose readings come from the equipment, the rest simulated
      measuredShare: r2(k.measured),
      electricityCostToday: r2(k.cost), pricePerKWh: r2(k.price),
    },
    // the pack's own figures, as the twin shows them (翻台率, 准时配送率 …)
    figures: kpiValues(sim).map((x) => ({ id: x.id, label: x.label, value: r2(x.value), text: x.text, sub: x.sub, measuredShare: r2(x.measured) })),
    shift: sim.shift || undefined, pause: sim.pause || undefined,
    places: sim.places.length ? sim.places.map((a) => ({
      id: a.id, area: a.place!.area, seats: a.place!.seats, state: a.state, people: a.count,
      minutes: Math.round((sim.elapsed - (a.since ?? 0)) / 60), source: reported(a) ? a.live!.src : 'sim',
    })) : undefined,
    queue: sim.venue ? sim.venue.queue.map((g) => ({ people: g.n, minutes: Math.round((sim.elapsed - g.at) / 60) })) : undefined,
    venue: sim.venue ? { ...sim.venue.figures(), day: sim.venue.day } : undefined,
    depot: sim.depot ? {
      ...sim.depot.figures(),
      batches: sim.depot.batches.map((b) => ({ no: b.no, product: b.product, qty: b.qty, made: hhmm(((b.made + 8 * 3600_000) % 86_400_000) / 1000), hoursLeft: Math.round((b.expires - sim.wall()) / 360_000) / 10 })),
    } : undefined,
    incoming: sim.supplier ? sim.incoming.map((d) => ({ no: d.no, from: d.from, items: d.items, eta: hhmm(((d.eta + 8 * 3600_000) % 86_400_000) / 1000) })) : undefined,
    inbound: sim.inbound ? { supplier: sim.inbound.supplier, due: hhmm(((sim.inbound.due + 8 * 3600_000) % 86_400_000) / 1000), late: sim.inbound.late && sim.wall() >= sim.inbound.due } : undefined,
    coldChain: sim.cold[1] ? r2(sim.cold[0] / sim.cold[1]) : undefined,
    lines: sim.lines.map((l, i) => ({
      id: l.id, name: l.name, area: areaName.get(l.layout.area), product: l.layout.product.name, oee: r2(k.lines[i].oee), throughputPerHour: r2(k.lines[i].tp), measuredShare: r2(k.lines[i].measured),
      good: l.good, scrap: l.scrap,
    })),
    alarms: sim.alarms.slice(0, 60).map((x) => ({ asset: x.asset, text: x.text, prio: x.prio, at: hhmm(x.at), active: x.active, acked: x.acked })),
    inventory: sim.inventory.map((i) => ({
      key: i.key, label: i.label, unit: i.unit, kind: i.kind === 'lend' ? '借用（会归还）' : '消耗（需补货）',
      capacity: i.cap, available: i.avail, inUse: i.kind === 'lend' ? i.cap - i.avail : undefined,
    })),
    assets: [...sim.assets.values()].map((a) => ({
      id: a.id, name: a.name, type: a.type, line: a.line?.name, area: a.line ? areaName.get(a.line.layout.area) : undefined, state: a.fault ? 'fault' : a.state, fault: a.fault?.text,
      temp: r2(a.temp), power: r2(a.power), vib: r2(a.vib), health: r2(a.health), util: r2(a.util), speed: r2(a.speed),
      // the machine's own body-temperature limits, so a reader can tell what the reading means
      tempWarn: a.spec?.warn, tempTrip: a.spec?.trip,
      live: liveFields(a) ? a.live!.src : undefined,
      tool: a.tool ? `${a.tool.label} ${a.tool.used}/${a.tool.life} 次（${Math.round((a.tool.used / a.tool.life) * 100)}%）${a.changing > 0 ? '，更换中' : ''}` : undefined,
    })),
  };
}

/** Everything a follower needs to match this plant; drains the event queue unless told not to. */
export function exportPlantState(sim: PlantSim, host: StateHost, drain = true): PlantState {
  const p3 = (v: number) => Math.round(v * 1000) / 1000;
  return {
    clock: p3(sim.clock), elapsed: p3(sim.elapsed), energy: p3(sim.energyKWh), power: p3(sim.powerKW), alarmSeq: host.getAlarmSeq(),
    assets: [...sim.assets.values()].map((a) => ({
      id: a.id, enabled: a.enabled, speed: a.speed, fault: a.fault, maint: p3(a.maint), state: a.state,
      temp: p3(a.temp), vib: p3(a.vib), power: p3(a.power), health: p3(a.health), util: p3(a.util), avail: p3(a.avail),
      cycles: a.cycles, progress: p3(a.progress), busy: a.busy?.id ?? null, reading: a.reading ?? null, rejects: a.rejects,
      verdict: a.verdict ?? null, stock: a.stock, count: a.count, battery: p3(a.battery), vel: p3(a.vel), task: a.task, live: a.live ?? null,
      toolUsed: a.tool?.used, toolLimit: a.tool?.limit, toolLife: a.tool?.life, changing: a.changing ? p3(a.changing) : undefined,
      since: a.place ? p3(a.since ?? 0) : undefined,
    })),
    lines: sim.lines.map((l) => ({
      id: l.id, spawnT: p3(l.spawnT), pid: l.pid, good: l.good, scrap: l.scrap, tp: l.doneTimes.length,
      lot: l.lot ? [l.lot.no, l.lot.supplier] as [string, string] : undefined,
      job: l.job ? [l.job.no, l.job.name, l.job.qty, l.job.good, l.job.issued] as [string, string, number, number, number] : undefined,
      products: l.products.map((x) => [x.id, p3(x.s), x.done, x.proc, p3(x.t), x.kind, p3(x.stall), x.held ?? null] as ProductTuple),
      groups: l.gate !== undefined ? l.products.map((x) => x.n ?? 0) : undefined,
      slots: l.gate !== undefined ? l.products.map((x) => x.slot ?? -1) : undefined,
    })),
    agvs: sim.agvs.map((g) => ({
      id: g.asset.id, idx: g.idx, x: p3(g.x), z: p3(g.z), heading: p3(g.heading), cargo: g.cargo, mode: g.mode,
      dwell: p3(g.dwell), waiting: g.waiting, waitedT: p3(g.waitedT), task: g.task,
    })),
    trucks: sim.trucks.map((t) => ({
      id: t.asset.id, idx: t.idx, x: p3(t.x), z: p3(t.z), heading: p3(t.heading), phase: t.phase, wait: p3(t.wait), dock: p3(t.dock), load: t.load,
    })),
    alarms: sim.alarms.slice(0, 80),
    log: sim.log.slice(0, 60),
    inventory: sim.inventory.map((i) => [i.key, i.avail, i.cap] as [string, number, number]),
    venue: sim.venue ? {
      q: sim.venue.queue.map((g) => [g.n, p3(g.at)] as [number, number]), day: { ...sim.venue.day }, rain: sim.venue.rain,
      orders: sim.venue.orders.length, counter: sim.venue.counter.length,
    } : undefined,
    depot: sim.depot ? {
      batches: sim.depot.batches.map((b) => [b.no, b.product, b.qty, b.made, b.expires] as [string, string, number, number, number]),
      samples: sim.depot.samples.length, otif: [sim.depot.otif.filter(Boolean).length, sim.depot.otif.length], wasted: sim.depot.wasted,
    } : undefined,
    incoming: sim.supplier ? sim.incoming.map((d) => [d.no, d.from, d.eta, d.items] as [string, string, number, Record<string, number>]) : undefined,
    cold: sim.cold[1] ? [sim.cold[0], sim.cold[1]] : undefined,
    rhythm: { shift: sim.shift, handover: sim.handoverUntil > sim.elapsed, pause: sim.pause, cost: Math.round(sim.costToday * 100) / 100, price: sim.price() },
    // whether it is late is only known once it was due
    inbound: sim.inbound ? { due: sim.inbound.due, at: sim.wall() >= sim.inbound.due ? sim.inbound.at : sim.inbound.due, load: sim.inbound.load, supplier: sim.inbound.supplier, late: sim.inbound.late && sim.wall() >= sim.inbound.due } : undefined,
    events: drain ? sim.events.splice(0) : [],
  };
}

/** Identifies the plant's structure; saved state only applies to the same structure. */
export function plantFingerprint(sim: PlantSim): string {
  const lines = sim.lines.map((l) => `${l.id}:${l.stations.map((a) => a.id).join(',')}`).join(';');
  return `${lines}|${sim.agvs.map((g) => g.asset.id).join(',')}|${sim.trucks.map((t) => t.asset.id).join(',')}`;
}

/**
 * Everything needed to carry on after a restart. The short trend buffers are left out (they
 * refill within minutes); SPC readings, which take much longer to accumulate, are kept.
 */
export function savePlantState(sim: PlantSim, host: StateHost): SavedPlant {
  const r = (v: number) => Math.round(v * 1000) / 1000;
  const assets = [...sim.assets.values()];
  return {
    fp: plantFingerprint(sim),
    state: exportPlantState(sim, host, false),
    done: sim.lines.map((l) => l.doneTimes.map(r)),
    spans: sim.lines.map(countSpan),
    meas: assets.filter((a) => a.hist.meas.length).map((a) => [a.id, a.hist.meas.map(r)]),
    repair: assets.filter((a) => a.repairAt !== undefined).map((a) => [a.id, a.repairAt!]),
    recond: host.getRepairs(),
    later: host.getLater(),
    lines: sim.lines.map((l) => ({
      lot: l.lot, job: l.job, last: l.last, pmWeek: l.pmWeek, planEff: l.planEff,
      // JSON has no Infinity: a stop still going on is saved open-ended
      pauses: l.pauses.map(([a, b]) => [a, Number.isFinite(b) ? b : null] as [number, number | null]), shiftMark: l.shiftMark, noJobUntil: l.noJobUntil,
    })),
    wip: sim.lines.map((l) => l.products.map((p) => {
      const { id: _i, s: _s, done: _d, proc: _p, t: _t, kind: _k, stall: _st, held: _h, ...rest } = p;
      return rest;
    })),
    venue: sim.venue ? {
      queue: sim.venue.queue, orders: sim.venue.orders, counter: sim.venue.counter, day: sim.venue.day, rain: sim.venue.rain,
      clear: sim.places.filter((a) => a.clear !== undefined).map((a) => [a.id, a.clear!] as [string, number]),
    } : undefined,
    depot: sim.depot ? { batches: sim.depot.batches, samples: sim.depot.samples, otif: sim.depot.otif, wasted: sim.depot.wasted, wastedDay: sim.depot.wastedDay, next: sim.depot.next } : undefined,
    incoming: sim.incoming,
    inbound: sim.inbound,
    rhythm: {
      shift: sim.shift, handoverUntil: sim.handoverUntil, pause: sim.pause, pauseUntil: sim.pauseUntil,
      paused: [...sim.assets.values()].filter((a) => a.pause).map((a) => a.id), cold: sim.cold, costToday: sim.costToday, today: host.getToday(),
    },
    seq: host.getSeq(),
  };
}

/** Points stations with slots and places at the units they hold, from the units' own records. */
function relink(sim: PlantSim) {
  for (const line of sim.lines) {
    if (line.gate === undefined) continue;
    for (const a of line.stations) {
      if (!a.slots) continue;
      a.count = 0;
      a.busy = null;
    }
    for (const p of line.products) {
      const a = p.proc >= 0 ? line.stations[p.proc] : null;
      if (!a?.slots) continue;
      a.count++;
      a.busy ??= p;
    }
    for (const pl of sim.places) if (pl.place!.line === line.id) pl.busy = line.products.find((p) => p.slot === pl.place!.slot) ?? null;
  }
}

/**
 * An order from a saved state as this line can carry on with it: its part number found again in
 * the line's own list (the place it had there may have moved), or none when the line no longer
 * makes that part (the company was changed under it: another product).
 */
function ownOrder(sim: PlantSim, line: Line, job: Job | undefined): Job | undefined {
  if (!job) return undefined;
  const k = sim.variants(line).findIndex((v) => v.partNo === job.partNo);
  return k < 0 ? undefined : { ...job, variant: k };
}

/** Carries on from a saved state; false (and nothing changed) if the plant's structure differs. */
export function restorePlantState(sim: PlantSim, saved: SavedPlant, host: StateHost): boolean {
  if (saved.fp !== plantFingerprint(sim)) return false;
  importPlantState(sim, saved.state, host);
  sim.lines.forEach((l, i) => {
    if (saved.done[i]) l.doneTimes = saved.done[i];
    // kept for a shorter window than the line counts over now: the older part is taken at its usual pace
    const had = saved.spans?.[i] ?? 3600;
    if (had < countSpan(l)) host.pretendDone(l, sim.elapsed - countSpan(l), sim.elapsed - had);
  });
  for (const [id, m] of saved.meas) {
    const a = sim.assets.get(id);
    if (a) a.hist.meas = m;
  }
  for (const [id, t] of saved.repair) {
    const a = sim.assets.get(id);
    if (a) a.repairAt = t;
  }
  host.setRepairs(saved.recond ?? []);
  host.setLater(saved.later ?? []);
  sim.lines.forEach((l, i) => {
    const x = saved.lines?.[i];
    if (x) {
      Object.assign(l, { lot: x.lot, job: ownOrder(sim, l, x.job), last: ownOrder(sim, l, x.last), pmWeek: x.pmWeek, planEff: x.planEff, shiftMark: x.shiftMark, noJobUntil: x.noJobUntil });
      l.pauses = (x.pauses ?? []).map(([a, b]) => [a, b ?? Infinity]);
    }
    // what the units carried: their lot, flaw, the time they need here, the group and its place
    const wip = saved.wip?.[i];
    if (wip) l.products.forEach((p, k) => Object.assign(p, wip[k] ?? {}));
  });
  relink(sim);
  const v = saved.venue;
  if (v && sim.venue) {
    Object.assign(sim.venue, { queue: v.queue, orders: v.orders, counter: v.counter, day: { ...sim.venue.day, ...v.day }, rain: v.rain });
    for (const [id, c] of v.clear) {
      const a = sim.assets.get(id);
      if (a) a.clear = c;
    }
  }
  const d = saved.depot;
  if (d && sim.depot) Object.assign(sim.depot, { batches: d.batches, samples: d.samples, otif: d.otif, wasted: d.wasted, wastedDay: d.wastedDay, next: d.next });
  if (saved.incoming) sim.incoming = saved.incoming;
  if (saved.inbound) {
    sim.inbound = saved.inbound;
    // a delivery sized when the lines were starved (saved by an earlier version) brings what they need
    const every = sim.layout.logistics.inbound.every;
    if (every) sim.inbound.load = Math.max(sim.inbound.load, host.deliveryLoad(every));
  }
  const r = saved.rhythm;
  if (r) {
    sim.shift = r.shift;
    sim.handoverUntil = r.handoverUntil;
    sim.pause = r.pause;
    sim.pauseUntil = r.pauseUntil;
    sim.cold = r.cold;
    sim.costToday = r.costToday;
    host.setToday(r.today);
    for (const id of r.paused) {
      const a = sim.assets.get(id);
      if (a) a.pause = r.pause || undefined;
    }
  }
  if (saved.seq !== undefined) host.setSeq(saved.seq);
  // carry on in the present: the plant's wall clock is now
  sim.epoch = Date.now() - sim.elapsed * 1000;
  return true;
}

/** Adopts the server's state; local motion continues from here until the next frame. */
export function importPlantState(sim: PlantSim, s: PlantState, host: StateHost) {
  sim.clock = s.clock;
  sim.elapsed = s.elapsed;
  sim.energyKWh = s.energy;
  sim.powerKW = s.power;
  host.setAlarmSeq(s.alarmSeq);
  const busy: [Asset, string][] = [];
  for (const x of s.assets) {
    const a = sim.assets.get(x.id);
    if (!a) continue;
    if (x.reading && x.reading.at !== a.reading?.at) {
      a.hist.meas.push(x.reading.v);
      if (a.hist.meas.length > 60) a.hist.meas.shift();
    }
    Object.assign(a, {
      enabled: x.enabled, speed: x.speed, fault: x.fault, maint: x.maint, state: x.state, temp: x.temp, vib: x.vib, power: x.power,
      health: x.health, util: x.util, avail: x.avail, cycles: x.cycles, progress: x.progress, reading: x.reading ?? undefined,
      rejects: x.rejects, verdict: x.verdict ?? undefined, stock: x.stock, count: x.count, battery: x.battery, vel: x.vel, task: x.task,
      live: x.live ?? undefined, busy: null, changing: x.changing ?? 0, since: x.since ?? a.since,
    });
    if (a.tool && x.toolUsed !== undefined) a.tool.used = x.toolUsed;
    if (a.tool && x.toolLimit !== undefined) a.tool.limit = x.toolLimit;
    if (a.tool && x.toolLife) a.tool.life = x.toolLife;
    if (x.busy) busy.push([a, x.busy]);
  }
  const byId = new Map<string, Product>();
  for (const x of s.lines) {
    const l = sim.lineById[x.id];
    if (!l) continue;
    l.spawnT = x.spawnT;
    l.pid = x.pid;
    // a follower shows the order the server is running; the server keeps its own
    if (x.job && sim.follower) l.job = { ...(l.job ?? ({} as Job)), no: x.job[0], name: x.job[1], qty: x.job[2], good: x.job[3], issued: x.job[4] };
    if (x.lot) l.lot = { no: x.lot[0], supplier: x.lot[1], factor: l.lot?.factor ?? 1, left: l.lot?.no === x.lot[0] ? l.lot.left : 0 };
    l.good = x.good;
    l.scrap = x.scrap;
    // Only the count of the last hour's completions matters locally (throughput KPI).
    if (l.doneTimes.length !== x.tp) l.doneTimes = new Array(x.tp).fill(sim.elapsed);
    l.products = x.products.map(([id, ps, done, proc, t, kind, stall, held]) => {
      const p: Product = { id, s: ps, done, proc, t, kind, stall, held: held ?? undefined };
      byId.set(id, p);
      return p;
    });
  }
  for (const [a, id] of busy) a.busy = byId.get(id) ?? null;
  // the groups on walk-flow lines and the places they hold
  for (const x of s.lines) {
    const l = sim.lineById[x.id];
    if (!l || (!x.groups && !x.slots)) continue;
    l.products.forEach((p, k) => {
      if (x.groups?.[k]) p.n = x.groups[k];
      if (x.slots && x.slots[k] >= 0) p.slot = x.slots[k];
    });
  }
  relink(sim);
  const v = s.venue;
  if (v && sim.venue && sim.follower) {
    sim.venue.queue = v.q.map(([n, at]) => ({ n, at, until: Infinity }));
    Object.assign(sim.venue.day, v.day);
    sim.venue.rain = v.rain;
    sim.venue.counter.length = v.counter;
  }
  if (s.depot && sim.depot && sim.follower) {
    sim.depot.batches = s.depot.batches.map(([no, product, qty, made, expires]) => ({ no, product, qty, made, expires }));
    sim.depot.wasted = s.depot.wasted;
    sim.depot.otif = [...Array(s.depot.otif[1])].map((_, i) => i < s.depot!.otif[0]);
    sim.depot.samples = Array.from({ length: s.depot.samples }, () => ['', '', 0] as [string, string, number]);
  }
  if (s.incoming && sim.follower) sim.incoming = s.incoming.map(([no, from, eta, items]) => ({ no, from, to: sim.layout.id, items, departed: 0, eta, planned: eta, full: true }));
  if (s.cold) sim.cold = [s.cold[0], s.cold[1]];
  if (s.inbound && sim.follower) sim.inbound = { ...s.inbound };
  if (s.rhythm && sim.follower) {
    sim.shift = s.rhythm.shift;
    sim.pause = s.rhythm.pause;
    sim.handoverUntil = s.rhythm.handover ? sim.elapsed + 1 : 0;
    sim.costToday = s.rhythm.cost;
  }
  for (const x of s.agvs) {
    const g = sim.agvs.find((val) => val.asset.id === x.id);
    if (g) Object.assign(g, { idx: x.idx, x: x.x, z: x.z, heading: x.heading, cargo: x.cargo, mode: x.mode, dwell: x.dwell, waiting: x.waiting, waitedT: x.waitedT, task: x.task });
  }
  for (const x of s.trucks) {
    const t = sim.trucks.find((val) => val.asset.id === x.id);
    if (t) Object.assign(t, { idx: x.idx, x: x.x, z: x.z, heading: x.heading, phase: x.phase, wait: x.wait, dock: x.dock, load: x.load });
  }
  sim.alarms = s.alarms;
  host.setRaised(new Set(s.alarms.filter((x) => x.active).map((x) => `${x.asset} ${x.code}`)));
  sim.log = s.log;
  for (const [k, avail, cap] of s.inventory ?? []) {
    const it = host.inv(k);
    if (it) Object.assign(it, { avail, cap });
  }
  sim.events.push(...s.events);
  sim.synced = true;
}
