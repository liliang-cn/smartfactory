// The "physical" side of the twin: a discrete simulation of the plant.
// The 3D view and UI only read this state and send commands through `command()`,
// so swapping it for a live MQTT/OPC UA feed means implementing the same surface.

import type { History } from './history';
import { Depot } from './depot';
import { stepAgv as runAgv, stepTruck as runTruck, type LogisticsHost } from './logistics';
import { buildSnapshot, exportPlantState, importPlantState, plantFingerprint, restorePlantState, savePlantState, type StateHost } from './state';
import { ingestField, stepTelemetry as runTelemetry, type TelemetryHost } from './telemetry';
import {
  AMBIENT, BUILTIN, HIST_LEN, STATE_LABEL, clamp, cools, countSpan, isMachineSpec, liveFields,
  machineSpec, pick, pickShare, rand, type SavedPlant,
} from './util';
import { intensity, reported, Venue } from './venue';
import type { PlantLayout } from '@/core/layout';
import type { PlantState } from '@/protocol/sfp';
import type {
  AgvState, Alarm, Asset, AssetState, Calibration, Command, CommandResult, Delivery, ExtOrder, InventoryState, Job, Later, Kpis, Line, LineKpi, LogEntry, OrderFeed,
  Product, ProductKind, SimEvent, TruckState,
} from './types';

export { AMBIENT, STATE_LABEL, countSpan, isMachineSpec, liveFields };
export type { PlantState, SavedPlant };

type AssetInit = Partial<Asset> & Pick<Asset, 'id' | 'name' | 'type'>;

export class PlantSim {
  readonly layout: PlantLayout;
  clock = 6 * 3600 + 12 * 60; // shift clock, seconds since midnight
  elapsed = 0;
  assets = new Map<string, Asset>();
  lines: Line[] = [];
  lineById: Record<string, Line> = {};
  agvs: AgvState[] = [];
  trucks: TruckState[] = [];
  alarms: Alarm[] = [];
  log: LogEntry[] = [];
  events: SimEvent[] = [];
  energyKWh = 0;
  powerKW = 0;
  wh!: Asset;
  fg!: Asset;
  private alarmSeq = 1;
  private histAcc = 0;
  /**
   * Follows a server that runs the authoritative simulation. The local copy keeps moving parts
   * and vehicles between server frames, but faults, alarms, the log, readings and rejects only
   * arrive from the server.
   */
  follower = false;
  /** what the site keeps a count of (tents, charcoal …) */
  inventory: InventoryState[] = [];
  /** the places of its stations with slots: tables, pitches */
  places: Asset[] = [];
  private doorLine = 0;
  /** guests, the queue at the door and the day's figures of a walk-flow site with demand */
  venue?: Venue;
  /** false until a follower has received its first state from the server */
  synced = true;
  /** hour-by-hour record for the history database (server only) */
  history?: History;
  /** the company's ERP orders, when it sends any */
  orders?: OrderFeed;
  /**
   * Steel heats received into the company's store, the oldest first: a line needing a new lot
   * takes the first one of its product's grade with enough left, instead of making one up.
   */
  heats?: { no: string; mill: string; material: string; kg: number }[];
  /** nobody will look at sparklines (history backfill, what-if runs): skip keeping them */
  headless = false;
  /** a headless run of a production plan: the orders each line is to run, in turn, in place of made-up ones */
  planFeed?: OrderFeed;
  /** `${asset} ${code}` of every active alarm, so clearing a condition that is not raised is cheap */
  private raised = new Set<string>();
  /** reconditioned tools coming back to stock: [inventory key, elapsed when back] */
  private repairs: [string, number, number?][] = [];

  constructor(layout: PlantLayout) {
    this.layout = layout;
    this.build();
  }

  // ---------- construction ----------

  private asset(def: AssetInit): Asset {
    let spec = def.machine ? machineSpec(def.machine) : BUILTIN[def.type];
    const w = this.layout.words;
    if (def.type === 'agv') spec = { ...spec!, label: w.vehicle };
    if (def.type === 'truck' && def.kind) spec = { ...spec!, label: def.kind === 'in' ? w.inTruck : w.outTruck };
    if (def.type === 'outfeed') spec = { label: w.outfeed };
    if (def.type === 'fgzone') spec = { label: `${w.goods}库` };
    if (def.type === 'table') spec = { label: def.place!.label === '桌' ? '餐桌' : def.place!.label };
    const a: Asset = {
      group: 'WH', s: 0, cycle: 0, stock: 0, cap: 0, count: 0, battery: 0, vel: 0, task: '', rejects: 0, arch: def.type,
      ...def,
      spec,
      enabled: true, speed: 1, fault: null, maint: 0, changing: 0, state: 'idle',
      temp: AMBIENT, vib: 0, power: 0, health: rand(0.74, 0.97), util: 0.7, avail: 0.97,
      cycles: Math.floor(rand(1200, 5200)), progress: 0, busy: null,
      hist: { temp: [], power: [], vib: [], level: [], meas: [] },
    };
    // Test stations start capable (Cpk around 1.3+) and only drift as they wear.
    // Pretend the last shift's worth of units went through, so the SPC chart starts full.
    if (a.measure) {
      a.health = rand(0.9, 0.98);
      for (let i = 0; i < 40; i++) this.measure(a, true);
    }
    if (isMachineSpec(spec)) a.temp = AMBIENT + spec.idleRise + (spec.runRise - spec.idleRise) * 0.7;
    this.assets.set(a.id, a);
    return a;
  }

  private build() {
    const L = this.layout;
    // lent items start all on the shelf; consumables start mostly stocked
    this.inventory = L.inventory.map((it) => ({ ...it, avail: it.kind === 'lend' ? it.cap : Math.round(it.cap * 0.8) }));
    for (const ll of L.lines) {
      const line = {
        id: ll.id, name: ll.name, note: ll.note, layout: ll, z: ll.z, x0: ll.x0, x1: ll.x1, len: ll.x1 - ll.x0,
        speed: ll.speed, gap: ll.gap, spawn: ll.spawn,
        products: [], spawnT: 0, pid: 0, good: 0, scrap: 0, doneTimes: [],
      } as unknown as Line;
      line.conveyor = this.asset({ ...ll.conveyor, type: 'conveyor', group: ll.id, line });
      line.infeed = this.asset({ id: ll.infeed.id, name: ll.infeed.name, cap: ll.infeed.cap, type: 'buffer', group: ll.id, line, stock: 26 });
      line.outfeed = this.asset({ id: ll.outfeed.id, name: ll.outfeed.name, cap: ll.outfeed.cap, type: 'outfeed', group: ll.id, line, count: Math.min(7, ll.outfeed.cap - 1) });
      line.pauses = [];
      line.stations = ll.stations.map((st) => this.asset({
        id: st.id, name: st.name, type: 'station', arch: st.machine.look.archetype, machine: st.machine, group: ll.id, line,
        s: st.x - ll.x0, cycle: st.cycle, makes: st.makes, measure: st.measure, take: st.take, give: st.give,
        slots: st.slots, seats: st.seats, bySize: st.bySize, until: st.until, perPerson: st.perPerson,
        // tools are part-way through their life when the shift starts
        tool: st.machine.tooling ? { ...st.machine.tooling, used: Math.floor(st.machine.tooling.life * rand(0.05, 0.97)) } : undefined,
      }));
      const gate = line.stations.findIndex((a) => a.slots);
      if (gate >= 0 && ll.places.length) line.gate = gate;
      for (const pl of ll.places) {
        const a = this.asset({
          id: pl.id, name: `${pl.area} ${pl.id}`, type: 'table', group: ll.id, line,
          place: { line: ll.id, station: pl.station, slot: pl.slot, area: pl.area, seats: pl.seats, label: pl.label, overnight: pl.overnight, x: pl.x, z: pl.z },
        });
        a.state = 'free';
        a.since = 0;
        this.places.push(a);
      }
      // Warm start: pretend the line has been running for the last counting window.
      const n = line.gate !== undefined && L.demand ? 0 : this.pretendDone(line, -countSpan(line), 0);
      line.good = n;
      line.scrap = Math.round(n * rand(0.01, 0.025));
      if (line.gate === undefined || !L.demand) this.seedProducts(line);
      this.lines.push(line);
      this.lineById[line.id] = line;
    }

    this.wh = this.asset({ id: L.warehouse.id, name: L.warehouse.name, type: 'warehouse', group: 'WH', stock: Math.round(L.warehouse.cap * 0.78), cap: L.warehouse.cap });
    this.fg = this.asset({ id: L.fg.id, name: L.fg.name, type: 'fgzone', group: 'WH', count: 40 + 20 * L.lines.length });
    this.fg.state = 'ok';

    for (const def of L.agvs) {
      const a = this.asset({ id: def.id, name: def.name, type: 'agv', group: 'LOG', battery: rand(62, 96) });
      const wp = def.route[0];
      const g: AgvState = { asset: a, route: def.route, idx: 1, x: wp.x, z: wp.z, heading: 0, cargo: null, mode: 'move', dwell: 0, waiting: false, waitedT: rand(0, 20), task: '' };
      a.agv = g;
      this.agvs.push(g);
    }

    this.trucks = L.trucks.map((def, i) => {
      const a = this.asset({ id: def.id, name: def.name, type: 'truck', group: 'LOG', carrier: def.carrier, kind: def.kind });
      const t: TruckState = { asset: a, route: def.route, kind: def.kind, idx: 1, x: def.route[0].x, z: def.route[0].z, heading: 0, phase: 'away', wait: 10 + i * 25, dock: 0, load: 0, vehicle: def.vehicle };
      a.truck = t;
      return t;
    });
    // the queue at the door is shown with the first line guests come in by
    this.doorLine = this.lines.find((l) => l.gate !== undefined)?.layout.no ?? 0;
    if (L.demand && this.places.length) {
      this.venue = new Venue(this, L.demand);
      this.venue.places = this.places;
      this.warmVenue();
    }
    if (L.logistics.inbound.every) {
      // material on hand to cover a delivery and a couple of hours over; the next one is due within the interval
      this.wh.stock = Math.min(this.wh.cap, this.stockTarget());
      this.planInbound(this.wall() - L.logistics.inbound.every * 0.5 * 3600_000);
    }
  }

  /**
   * The plant's clock was set before it ran at all (a backfill, a test): a site guests come to
   * starts over as that hour has it, not as the hour it was built in.
   */
  rewarm() {
    if (!this.venue || this.elapsed > 0) return;
    for (const line of this.lines) {
      if (line.gate === undefined) continue;
      line.products.length = 0;
      for (const a of line.stations) {
        a.busy = null;
        if (a.slots) a.count = 0;
      }
    }
    for (const a of this.places) Object.assign(a, { state: 'free', count: 0, since: 0, busy: null });
    for (const it of this.inventory) if (it.kind === 'lend') it.avail = it.cap;
    this.venue.queue.length = 0;
    this.warmVenue();
  }

  /**
   * Warm start of a site guests come to: its places as full as the hour usually has them, the
   * groups part-way through their stay, and a queue at the door at a peak.
   */
  private warmVenue() {
    const v = this.venue!;
    const local = this.wall() + 8 * 3600_000;
    const h = (local % 86_400_000) / 3_600_000;
    this.clock = (local % 86_400_000) / 1000;
    if (this.shut(Math.floor(h))) return;
    const d = v.demand;
    const dow = new Date(local).getUTCDay();
    let busy = intensity(d.curve, h) * (d.week?.[dow] ?? 1);
    const sizes = d.sizes;
    for (const line of this.lines) {
      if (line.gate === undefined) continue;
      const st = line.stations[line.gate];
      if (st.until !== undefined) {
        // kept overnight: who checked in since this day's arrivals began (yesterday's, before check-out)
        const day = h < st.until ? (dow + 6) % 7 : dow;
        let all = 0;
        let sofar = 0;
        for (let x = 0; x < 24; x += 0.5) {
          const k = intensity(d.curve, x);
          all += k;
          if (h < st.until || x <= h) sofar += k;
        }
        // groups a pitch gets in a day: the rate over the day's curve (half-hour samples)
        busy = Math.min(0.95, (d.week?.[day] ?? 1) * d.rate * 0.5 * all) * (all ? sofar / all : 0);
      }
      let kind = line.layout.input;
      for (let i = 0; i < line.gate; i++) kind = line.stations[i].makes ?? kind;
      for (const place of this.places) {
        if (place.place!.line !== line.id || Math.random() > Math.min(0.95, busy * 1.1)) continue;
        let r = Math.random() * sizes.reduce((a, b) => a + b, 0);
        let n = 1;
        for (let i = 0; i < sizes.length; i++) if ((r -= sizes[i]) <= 0) { n = i + 1; break; }
        n = Math.min(n, place.place!.seats);
        const p: Product = { id: `${line.id}-${++line.pid}`, s: st.s, done: line.gate - 1, proc: line.gate, t: 0, kind, stall: 0, n, arr: this.elapsed, w: rand(0, 600), slot: place.place!.slot, spend: 0 };
        p.need = this.stay(st, p) ?? st.cycle;
        // last night's guests, before check-out: they leave this morning
        if (st.until !== undefined && h < st.until) p.need = Math.max(600, (st.until - h) * 3600 + rand(-0.75, 0.5) * 3600);
        // a stay that ends at check-out began recently; a meal is part-way through
        p.t = st.until !== undefined ? rand(0, 3600) : p.need * rand(0.05, 0.9);
        // what they were lent and took on the way in
        for (let i = 0; i < line.gate; i++) {
          const a = line.stations[i];
          if (a.take) this.takeInv(p, a.perPerson ? this.appetite(a.take, n) : a.take);
        }
        line.products.push(p);
        v.seat(p, place);
        place.since = this.elapsed - p.t;
        st.count++;
        st.busy ??= p;
      }
      line.products.sort((a, b) => b.s - a.s);
    }
    v.sessions.length = 0;
    v.day.sessions = 0;
    v.day.seated = 0;
    v.day.waitSum = 0;
    for (let i = 0; i < Math.min(d.balk, Math.max(0, Math.round((busy - 0.8) * 12))); i++) v.queue.push({ n: 1 + Math.floor(Math.random() * 4), at: this.elapsed - rand(0, 900), until: this.elapsed + rand(d.patience[0], d.patience[1]) * 60 });
  }

  private seedProducts(line: Line) {
    const st = line.stations;
    for (let s = line.len - 2.2; s > 1.5; s -= rand(2.6, 4.2)) {
      if (st.some((a) => Math.abs(a.s - s) < 0.6)) continue;
      let done = -1;
      st.forEach((a, i) => { if (a.s < s) done = i; });
      let kind: ProductKind = line.layout.input;
      for (let i = 0; i <= done; i++) kind = st[i].makes ?? kind;
      line.products.push({ id: `${line.id}-${++line.pid}`, s, done, proc: -1, t: 0, kind, stall: 0 });
    }
  }

  // ---------- simulation ----------

  /**
   * Plant time is China wall-clock time: `epoch` is the wall-clock moment of elapsed 0 (now, for a
   * plant built now; set back for a history backfill). A follower takes the server's clock instead.
   */
  epoch = Date.now();
  /** shipments, deliveries and complaints waiting for their time, earliest first */
  later: Later[] = [];
  private seq = 0;
  /** night shift now, and the hour of the week the calendar was last checked */
  private night = false;
  /** outside opening hours: lines take in nothing new */
  private closed = false;
  private calHour = -1;
  private calMinute = -1;
  /** the plant that keeps this one stocked, deliveries on their way here, and the depot this plant is for others */
  supplier?: PlantSim;
  incoming: Delivery[] = [];
  depot?: Depot;
  /** the next scheduled material delivery: when it is due, when it will come, how much */
  inbound?: { due: number; at: number; load: number; supplier: string; late: boolean; told?: boolean };
  /** the shift on now, the elapsed its handover ends, a meal break and the elapsed it ends */
  shift = '';
  handoverUntil = 0;
  pause = '';
  pauseUntil = 0;
  /** today's cold-chain machine-seconds within limits, of all; electricity 元 today; the day they count */
  cold: [number, number] = [0, 0];
  costToday = 0;
  private today = -1;

  wall() { return this.epoch + this.elapsed * 1000; }

  /** Whether the lines are meant to be running now: not closed, not on a meal break (what OEE counts time over). */
  planned() {
    return !this.closed && !this.pause;
  }

  /** 元/kWh of the company's tariff now. */
  price() {
    const t = this.layout.tariff;
    if (!t) return 0;
    const h = Math.floor(this.clock / 3600) % 24;
    return t.power.find((p) => h >= p.from && h < p.to)?.price ?? 0;
  }

  /** the tariff's price this minute */
  private priceNow = 0;

  /** How fast a crew works at a machine now: slower at handover, not at all on a meal break. */
  private crewPace(a: Asset) {
    if (a.pause) return 0;
    if (this.handoverUntil > this.elapsed && a.machine?.crew !== false) return this.layout.calendar?.shifts?.pace ?? 1;
    return 1;
  }

  /** Once a minute: shift handovers and meal breaks. */
  private minute(m: number) {
    this.priceNow = this.price();
    const cal = this.layout.calendar;
    const sh = cal?.shifts;
    if (sh) {
      const names = sh.names ?? (sh.at.length === 3 ? ['早班', '中班', '夜班'] : sh.at.length === 2 ? ['白班', '夜班'] : sh.at.map((_, i) => `${i + 1} 班`));
      // the shift on now: the last change at or before this minute
      const order = sh.at.map((h, i) => [Math.round(h * 60) % 1440, i] as const).sort((x, y) => x[0] - y[0]);
      const cur = [...order].reverse().find(([at]) => at <= m) ?? order[order.length - 1];
      const name = names[cur[1]] ?? '';
      if (this.shift && name !== this.shift && cur[0] === m) this.handover(this.shift, name, sh.handover);
      this.shift = name;
    }
    if (this.pause && this.pauseUntil <= this.elapsed) {
      this.pause = '';
      for (const line of this.lines) for (const a of line.stations) a.pause = undefined;
    }
    for (const b of cal?.breaks ?? []) {
      if (Math.round(b.at * 60) % 1440 !== m || this.closed) continue;
      this.pause = b.label;
      this.pauseUntil = this.elapsed + b.minutes * 60;
      for (const line of this.lines) {
        line.pauses.push([this.elapsed, this.pauseUntil]);
        for (const a of line.stations) if (a.machine?.crew !== false) a.pause = b.label;
      }
      this.note(this.lines[0]?.stations[0] ?? this.wh, `${b.label} ${b.minutes} 分钟：各${this.layout.words.line}暂停投料，人工${this.layout.words.machine}停下`, 'op');
    }
  }

  /** The outgoing shift hands over: crews slow down for a while, and each line's handover note goes into the log. */
  private handover(from: string, to: string, minutes: number) {
    this.handoverUntil = this.elapsed + minutes * 60;
    const w = this.layout.words;
    for (const line of this.lines) {
      const was = line.shiftMark ?? { good: line.good, scrap: line.scrap };
      const alarms = this.alarms.filter((x) => x.active && line.stations.some((a) => a.id === x.asset)).length;
      const tools = line.stations.filter((a) => a.tool && a.tool.used / a.tool.life >= 0.8).map((a) => `${a.id} ${a.tool!.label} ${Math.round((a.tool!.used / a.tool!.life) * 100)}%`);
      const down = line.stations.filter((a) => a.fault || a.maint > 0).map((a) => `${a.id}${a.fault ? '故障' : '保养中'}`);
      this.note(line.stations[0], `交接班 ${from}→${to}：${line.name}本班${w.goods} ${line.good - was.good}，不合格 ${line.scrap - was.scrap}，未消除报警 ${alarms} 条${tools.length ? `；注意 ${tools.join('、')}` : ''}${down.length ? `；${down.join('、')}` : ''}${line.job ? `；在做 ${line.job.no} ${line.job.good}/${line.job.qty}` : ''}`, 'op');
      line.shiftMark = { good: line.good, scrap: line.scrap };
    }
  }

  /** The next scheduled material delivery after `after`: one supplier, sometimes late. */
  private planInbound(after: number) {
    const every = this.layout.logistics.inbound.every;
    if (!every) return;
    const sups = this.lines.flatMap((l) => l.layout.product.suppliers ?? []);
    const s = pickShare(sups) ?? { name: '', late: 0.1, share: 1 };
    const late = Math.random() < (s.late ?? 0.1);
    const due = after + every * 3600_000;
    const [d0, d1] = this.layout.logistics.inbound.delay ?? [1.5, 6];
    this.inbound = { due, at: due + (late ? rand(d0, d1) * 3600_000 : rand(-10, 10) * 60_000), load: this.deliveryLoad(every), supplier: s.name, late };
  }

  /** What the lines use over the interval at the pace they run. */
  private deliveryLoad(every: number) {
    const use = this.lines.reduce((n, l) => n + ((every * 3600) / Math.max(...l.stations.map((a) => a.cycle))) * this.supplyEff(l), 0);
    return Math.round(use * 1.02);
  }

  /** Material this plant keeps to cover a late delivery: two hours of use on top of a delivery's worth. */
  private stockTarget() {
    const lg = this.layout.logistics.inbound;
    const use = this.lines.reduce((n, l) => n + (3600 / Math.max(...l.stations.map((a) => a.cycle))) * this.supplyEff(l), 0);
    return Math.round(use * ((lg.every ?? 0) + 2));
  }

  /**
   * The pace a delivery is sized for. A line's order efficiency is what it really achieved, so a
   * line short of material would size the next delivery for its starved pace, and run shorter still:
   * the store is bought for at least a healthy line's pace, and a full store just takes less.
   */
  private supplyEff(l: Line) {
    return Math.max(l.planEff ?? 0.75, 0.85);
  }

  private advanceClock(dt: number) {
    this.elapsed += dt;
    if (this.follower) {
      this.clock += dt;
      // the server's lines take in nothing outside opening hours: neither does the local copy
      this.closed = this.shut(Math.floor(this.clock / 3600) % 24);
      return;
    }
    const local = this.wall() + 8 * 3600_000;
    this.clock = (local % 86_400_000) / 1000;
    while (this.later.length && this.later[0].at <= this.wall()) this.happen(this.later.shift()!);
    const hour = Math.floor(local / 3_600_000);
    if (hour !== this.calHour) {
      this.calHour = hour;
      this.calendar(local);
    }
    const minute = Math.floor(local / 60_000) % 1440;
    if (minute !== this.calMinute) {
      this.calMinute = minute;
      this.minute(minute);
      const day = Math.floor((local - 5 * 3600_000) / 86_400_000);
      if (day !== this.today) {
        this.today = day;
        this.cold = [0, 0];
        this.costToday = 0;
      }
      // the plant's clock was moved (a backfill, a test): the delivery plan starts over from now
      const every = this.layout.logistics.inbound.every;
      if (this.inbound && every && Math.abs(this.inbound.due - this.wall()) > (every + 8) * 3600_000) this.planInbound(this.wall() - every * 0.5 * 3600_000);
      const ib = this.inbound;
      if (ib?.late && !ib.told && this.wall() >= ib.due) {
        ib.told = true;
        this.raise(this.wh, 'late-delivery', 2, `${ib.supplier || '供应商'}${this.layout.words.raw}送货延误，预计晚到 ${((ib.at - ib.due) / 3600_000).toFixed(1)} 小时`);
      }
      if (ib && this.wall() >= ib.at) this.clear(this.wh, 'late-delivery');
    }
  }

  /** Whether hour h of the day is outside the opening hours (never, when there are none). */
  private shut(h: number) {
    const o = this.layout.calendar?.open;
    if (!o || o.from === o.to % 24) return false;
    return !(o.from < o.to ? h >= o.from && h < o.to : h >= o.from || h < o.to);
  }

  /** Once an hour: night shift or not, and whether a line's weekly planned maintenance starts now. */
  private calendar(local: number) {
    const cal = this.layout.calendar;
    const h = Math.floor(local / 3_600_000) % 24;
    const n = cal?.night;
    this.night = !!n && (n.from < n.to ? h >= n.from && h < n.to : h >= n.from || h < n.to);
    const was = this.closed;
    // a day off (周日休息): the lines take in nothing all day, like closed hours
    const off = cal?.off?.includes(new Date(local).getUTCDay()) ?? false;
    this.closed = this.shut(h) || off;
    // closed hours are planned stops: not counted against the lines' performance
    if (this.closed && !was) for (const line of this.lines) line.pauses.push([this.elapsed, Infinity]);
    // closing time: guests still at their tables finish up within half an hour (a stay overnight goes on)
    if (this.closed && !was && this.venue) {
      for (const line of this.lines) {
        for (const p of line.products) {
          const a = p.proc >= 0 ? line.stations[p.proc] : null;
          if (a?.slots && a.until === undefined) p.need = Math.min(p.need ?? a.cycle, p.t + rand(600, 1800));
        }
      }
    }
    if (!this.closed && was) for (const line of this.lines) { const last = line.pauses[line.pauses.length - 1]; if (last && last[1] === Infinity) last[1] = this.elapsed; }
    const pm = cal?.pm;
    if (!pm || h !== pm.start) return;
    const day = new Date(local).getUTCDay();
    const week = Math.floor(local / (7 * 86_400_000));
    for (const line of this.lines) {
      // lines take turns through the week
      if ((line.layout.no - 1) % 7 !== day || line.pmWeek === week) continue;
      line.pmWeek = week;
      for (const a of line.stations) {
        if (liveFields(a)) continue;
        a.maint = Math.max(a.maint, pm.hours * 3600);
      }
      this.note(line.stations[0], `${line.name}每周计划保养 ${pm.hours} 小时`, 'op');
    }
  }

  // ---------- work orders and part numbers ----------

  /** The part numbers a line can run (one, when the product names none). */
  variants(line: Line) {
    const p = line.layout.product;
    return p.variants?.length ? p.variants : [{ partNo: p.partNo ?? p.key, name: p.name, weight: p.weight, input: p.input, share: 1 }];
  }

  /**
   * The next work order: about a day's output of one part number. Orders often repeat the part
   * that is running; a different one means changing over to that part's own tools first.
   */
  private newJob(line: Line) {
    // what-if runs and backfills make up their own orders and leave the ERP's queue alone
    const ext = this.headless ? this.planFeed?.take(line) : this.orders?.take(line);
    if (ext === null) {
      // the ERP has nothing for this line: it waits, and remembers the part it last ran
      if (line.job) line.last = line.job;
      line.job = undefined;
      return;
    }
    if (ext) return this.extJob(line, ext);
    const vs = this.variants(line);
    const prev = line.job ?? line.last;
    // a job taken over from the server may carry no variant, or one this line no longer has
    let v = Math.min(prev?.variant ?? 0, vs.length - 1);
    const L = line.layout;
    // the week's order mix: how much is called off today, and which part number the day favours
    const week = this.layout.calendar?.week;
    const dow = new Date(this.wall() + 8 * 3600_000).getUTCDay();
    if (!prev || (vs.length > 1 && Math.random() > 0.35)) {
      const weight = (x: (typeof vs)[number], i: number) => (x.share ?? 1) * (week && vs.length > 1 && i === dow % vs.length ? 2.5 : 1);
      let r = Math.random() * vs.reduce((s, x, i) => s + weight(x, i), 0);
      v = Math.max(0, vs.findIndex((x, i) => (r -= weight(x, i)) <= 0));
    }
    const neck = Math.max(...line.stations.map((a) => a.cycle));
    const base = L.order.qty * (week?.[dow] ?? 1);
    let qty = base >= 100 ? Math.max(50, Math.round((base * rand(0.6, 1.4)) / 10) * 10) : Math.max(1, Math.round(base * rand(0.6, 1.4)));
    const pr0 = L.product;
    const allowed0 = (pr0.customers ?? []).filter((c) => !vs[v].customers || vs[v].customers!.includes(c.name));
    const cust = pickShare(allowed0.length ? allowed0 : (pr0.customers ?? [])) ?? { name: pr0.customer ?? '', transit: 24 };
    // made to stock for the company's own sites: only what their stock and the orders in hand do not cover
    if (this.depot && this.depot.outletNames().includes(cust.name)) {
      qty = this.depot.plan(line, L.order.qty);
      if (!qty) {
        if (line.job) line.last = line.job;
        line.job = undefined;
        line.noJobUntil = this.elapsed + 600;
        return;
      }
    }
    const now = this.wall();
    const d = new Date(now + 8 * 3600_000).toISOString();
    const ymd = d.slice(2, 4) + d.slice(5, 7) + d.slice(8, 10);
    const seq = (prev?.seq ?? 0) + 1;
    const parts = L.order.no.split('-');
    const pr = L.product;
    line.job = {
      no: `${parts[0] || 'MO'}-${ymd}-${parts[parts.length - 1]}${String(seq % 100).padStart(2, '0')}`, seq, variant: v,
      partNo: vs[v].partNo, name: vs[v].name, weight: vs[v].weight ?? L.product.weight ?? 0, input: vs[v].input ?? L.product.input ?? 0, qty, good: 0, scrap: 0, issued: now,
      // the planner promises at the efficiency the line's recent orders ran at, plus three hours:
      // a bad day (a breakdown, no spare die, a bad heat, a changeover) makes the order late
      due: now + ((qty * neck) / (line.planEff ?? 0.75)) * 1000 + 3 * 3600_000,
      heat: line.lot?.no ?? '', supplier: line.lot?.supplier ?? '',
      customer: cust.name, transit: cust.transit ?? 24, price: vs[v].price ?? pr.price ?? 0, promise: 0,
    };
    // the delivery date the customer is promised: done by the due date, on the road, a day's margin
    line.job.promise = line.job.due + (line.job.transit + 24) * 3600_000;
    if (prev && prev.variant !== v) this.changeover(line, prev, line.job);
  }

  /** Starts an ERP order: its part number, quantity, customer and due date as the ERP gave them. */
  private extJob(line: Line, o: ExtOrder) {
    const vs = this.variants(line);
    const prev = line.job ?? line.last;
    let v = vs.findIndex((x) => x.partNo === o.partNo);
    if (v < 0) v = Math.min(prev?.variant ?? 0, vs.length - 1);
    const L = line.layout;
    const pr = L.product;
    const neck = Math.max(...line.stations.map((a) => a.cycle));
    const now = this.wall();
    const cust = (pr.customers ?? []).find((c) => c.name === o.customer);
    const transit = cust?.transit ?? 24;
    const due = o.due ?? now + ((o.qty * neck) / (line.planEff ?? 0.75)) * 1000 + 3 * 3600_000;
    line.job = {
      no: o.no, seq: (prev?.seq ?? 0) + 1, variant: v, partNo: o.partNo || vs[v].partNo, name: o.name || vs[v].name,
      weight: vs[v].weight ?? pr.weight ?? 0, input: vs[v].input ?? pr.input ?? 0, qty: o.qty, good: 0, scrap: 0, issued: now, due,
      heat: line.lot?.no ?? '', supplier: line.lot?.supplier ?? '',
      customer: o.customer ?? cust?.name ?? pr.customer ?? '', transit, price: o.price ?? vs[v].price ?? pr.price ?? 0,
      promise: due + (transit + 24) * 3600_000, ext: true,
    };
    line.last = undefined;
    if (prev && prev.variant !== v) this.changeover(line, prev, line.job);
    (this.headless ? this.planFeed : this.orders)?.event({ kind: 'start', no: o.no, plant: this.layout.id, line: line.id, good: 0, scrap: 0, plantName: this.layout.name, lineName: line.name });
  }

  /**
   * Applies fitted parameters to a machine in place of its template's (an empty calibration puts
   * the template's back). Says whether the plant has the machine.
   */
  calibrate(id: string, c: Calibration): boolean {
    const a = this.assets.get(id);
    const s = a?.spec;
    if (!a || !isMachineSpec(s)) return false;
    // the template's values, taken once, so a calibration can always be undone
    a.template ??= {
      idleRise: s.idleRise, runRise: s.runRise, tau: s.tau ?? 40, pIdle: s.pIdle, pRun: s.pRun, vib: s.vib, cycle: a.cycle,
      mtbf: a.machine?.upkeep.mtbf ?? 3.33, repair: a.machine?.upkeep.repair ?? [1, 3],
    };
    const t = a.template;
    const v = { ...t, ...c };
    a.spec = { ...s, idleRise: v.idleRise!, runRise: v.runRise!, tau: v.tau, pIdle: v.pIdle!, pRun: v.pRun!, vib: v.vib! };
    a.cycle = v.cycle!;
    a.calib = Object.keys(c).length ? { ...c } : undefined;
    return true;
  }

  /** What each reporting machine's model got wrong since the last call (and starts over). */
  takeResiduals() {
    const out: { asset: string; field: string; seconds: number; mean: number; mae: number; within: number }[] = [];
    for (const a of this.assets.values()) {
      if (!a.resid) continue;
      for (const [f, r] of Object.entries(a.resid)) {
        if (r.s > 0) out.push({ asset: a.id, field: f, seconds: r.s, mean: r.sum / r.s, mae: r.abs / r.s, within: r.ok / r.s });
      }
      a.resid = undefined;
    }
    return out;
  }

  /** Stops an ERP order the ERP took back; the line goes on with its next one. */
  dropOrder(no: string) {
    for (const line of this.lines) {
      if (line.job?.ext && line.job.no === no) {
        line.last = line.job;
        line.job = undefined;
        this.note(line.stations[0], `${line.name}${this.layout.terms.order?.tab ?? '工单'} ${no} 已撤回`, 'op');
      }
    }
  }

  /** Changes a line over to another part number: every tooled machine mounts that part's tools. */
  private changeover(line: Line, from: Job, to: Job) {
    for (const a of line.stations) {
      const t = a.tool;
      if (!t || liveFields(a)) continue;
      a.dies ??= {};
      a.dies[from.variant] = t.used;
      // the other part's tools come out of storage as worn as they were put away
      t.used = a.dies[to.variant] ?? Math.floor(t.life * rand(0.05, 0.7));
      a.changeReason = '换型';
      a.changing = Math.max(a.changing, t.change);
      a.setupLeft = t.setup ?? 0;
      a.sinceChange = 0;
    }
    this.note(line.stations[0], `${line.name}换型：${from.name} → ${to.name}（${this.layout.terms.order?.tab ?? '工单'} ${to.no}）`, 'op');
  }

  private jobOutput(line: Line, p?: Product) {
    const j = line.job;
    if (!j) return;
    j.good++;
    // a flaw final inspection did not catch goes to the customer
    if (p?.flaw) {
      j.escapes ??= {};
      j.escapes[p.flaw] = (j.escapes[p.flaw] ?? 0) + 1;
    }
    if (j.good >= j.qty) {
      j.done = this.wall();
      const neck = Math.max(...line.stations.map((a) => a.cycle));
      const ran = Math.min(1, Math.max(0.2, (j.qty * neck) / Math.max(1, (j.done - j.issued) / 1000)));
      line.planEff = 0.7 * (line.planEff ?? 0.75) + 0.3 * ran;
      this.history?.jobDone(line, j);
      if (j.ext) (this.headless ? this.planFeed : this.orders)?.event({ kind: 'done', no: j.no, plant: this.layout.id, line: line.id, good: j.good, scrap: j.scrap, plantName: this.layout.name, lineName: line.name });
      // for the company's own sites: into stock for the next delivery round; else it leaves with the next scheduled pickup
      if (this.depot && this.depot.outletNames().includes(j.customer)) this.depot.add(line, j);
      else this.schedule({ at: j.done + rand(2, 16) * 3600_000, kind: 'ship', data: { line: line.id, job: { ...j, escapes: { ...(j.escapes ?? {}) } } } });
      this.newJob(line);
    }
  }

  /** A new material lot (one steel heat) for a line, drawn from the product's suppliers. */
  private newLot(line: Line) {
    const prod = line.layout.product;
    const sups = prod.suppliers?.length ? prod.suppliers : [{ name: '', share: 1, bad: 0, factor: 1, lead: 20, late: 0.1, price: undefined }];
    // a heat is around 40 t of steel
    const left = Math.max(1, Math.round(40_000 / (prod.input ?? 40)));
    const tonnes = Math.round((left * (prod.input ?? 40)) / 100) / 10;
    // a heat from the company's store, when it has one of this grade: at most a usual lot of it
    const grade = (prod.material ?? '').toLowerCase();
    const kg = prod.input ?? 40;
    const stored = grade ? this.heats?.find((h) => h.material.toLowerCase() === grade && h.kg >= kg) : undefined;
    if (stored) {
      const n = Math.min(left, Math.floor(stored.kg / kg));
      stored.kg -= n * kg;
      line.lot = { no: stored.no, supplier: stored.mill, factor: rand(0.8, 1.25), left: n };
      return;
    }
    // incoming inspection catches some bad heats; those go back to the mill and another is drawn
    for (let tries = 0; ; tries++) {
      const s = pickShare(sups)!;
      const bad = Math.random() < (s.bad ?? 0);
      const factor = (bad ? (s.factor ?? 1) : 1) * rand(0.8, 1.25);
      const d = new Date(this.wall() + 8 * 3600_000);
      const no = `${String(d.getUTCFullYear()).slice(2)}${'ABCDEFGHJK'[Math.floor(Math.random() * 10)]}${String(Math.floor(Math.random() * 1e5)).padStart(5, '0')}`;
      const caught = bad && tries < 3 && Math.random() < (this.layout.qa?.incoming ?? 0.3);
      if (s.price) {
        const received = this.wall() - rand(0.5, 6) * 86_400_000;
        const late = Math.random() < (s.late ?? 0.1);
        const promised = received - (late ? rand(1, 6) : -rand(0, 1.5)) * 86_400_000;
        const price = Math.round(s.price * rand(0.98, 1.03));
        this.history?.purchase({
          po: `PO-${this.ymd(received)}-${String(++this.seq).padStart(4, '0')}`, heat: no, supplier: s.name, material: prod.material ?? '',
          line: line.id, part: prod.key, tonnes, price, amount: Math.round(tonnes * price),
          ordered: promised - (s.lead ?? 20) * 86_400_000, promised, received,
          result: caught ? '拒收' : '合格', reason: caught ? pick(['超声探伤不合格', '低倍组织不合格', '非金属夹杂超标']) : '',
        });
      }
      if (caught) continue;
      line.lot = { no, supplier: s.name, factor, left };
      return;
    }
  }

  /** Completion times for a stretch the line is taken to have run through at its usual pace; the count. */
  private pretendDone(line: Line, from: number, to: number) {
    const n = Math.max(1, Math.round(((to - from) / Math.max(...line.stations.map((s) => s.cycle))) * rand(0.78, 0.88)));
    const at = Array.from({ length: n }, (_, i) => from + (i + Math.random()) * ((to - from) / n));
    line.doneTimes = [...at, ...line.doneTimes];
    return n;
  }

  /** The next purchase / shipment / delivery number. */
  nextSeq() {
    return ++this.seq;
  }

  /** A delivery round on its way here from the plant that keeps this one stocked. */
  receive(d: Delivery) {
    let i = this.incoming.length;
    while (i > 0 && this.incoming[i - 1].eta > d.eta) i--;
    this.incoming.splice(i, 0, d);
  }

  /** A delivery that arrived: what it brought goes on the shelves. */
  private unload(d: Delivery, by: Asset) {
    const got: string[] = [];
    for (const [k, n] of Object.entries(d.items)) {
      const it = this.inv(k);
      if (!it) continue;
      const add = Math.min(n, it.cap - it.avail);
      it.avail += add;
      got.push(`${it.label} +${add} ${it.unit}`);
    }
    const late = Math.round((this.wall() - d.planned) / 60_000);
    this.note(by, `${d.no} 到货：${got.join('，')}${late > 10 ? `，晚到 ${late} 分钟` : ''}`, 'info');
  }

  ymd(ms: number) {
    const d = new Date(ms + 8 * 3600_000).toISOString();
    return d.slice(2, 4) + d.slice(5, 7) + d.slice(8, 10);
  }

  private schedule(e: Later) {
    let i = this.later.length;
    while (i > 0 && this.later[i - 1].at > e.at) i--;
    this.later.splice(i, 0, e);
  }

  /** Goods leave for the customer, arrive, and sometimes come back as a complaint. */
  private happen(e: Later) {
    const line = this.lineById[e.data.line as string];
    if (!line) return;
    if (e.kind === 'ship') {
      const j = e.data.job as Job;
      const f = pickShare(this.layout.freight) ?? { carrier: '', late: 0.1, truck: 25 };
      const tonnes = Math.round((j.good * j.weight) / 100) / 10;
      const delayed = Math.random() < f.late;
      const road = j.transit * rand(0.9, 1.15) + (delayed ? rand(8, 36) : 0);
      const ship = {
        no: `SH-${this.ymd(e.at)}-${String(++this.seq).padStart(4, '0')}`, order: j.no, line: line.id, customer: j.customer, part: j.partNo, partName: j.name,
        units: j.good, tonnes, trucks: Math.max(1, Math.ceil(tonnes / f.truck)), carrier: f.carrier,
        departed: e.at, eta: e.at + j.transit * 3600_000, delivered: null as number | null, promise: j.promise, revenue: Math.round(j.good * j.price),
        // the steel in these parts at the price paid for the heat's mill
        materialCost: Math.round(((j.good * j.input) / 1000) * (line.layout.product.suppliers?.find((x) => x.name === j.supplier)?.price ?? 0)),
      };
      this.history?.shipment(line, ship);
      this.schedule({ at: e.at + road * 3600_000, kind: 'deliver', data: { line: line.id, ship, escapes: j.escapes ?? {} } });
    } else if (e.kind === 'deliver') {
      const ship = { ...(e.data.ship as Record<string, unknown>), delivered: e.at };
      this.history?.shipment(line, ship);
      // the customer finds some of the flawed units at incoming inspection or on their line
      for (const [type, n] of Object.entries(e.data.escapes as Record<string, number>)) {
        let found = 0;
        for (let k = 0; k < n; k++) if (Math.random() < (this.layout.qa?.found ?? 0.6)) found++;
        if (found) this.schedule({ at: e.at + rand(1, 12) * 86_400_000, kind: 'complain', data: { line: line.id, ship, type, qty: found } });
      }
    } else if (e.kind === 'complain') {
      const ship = e.data.ship as Record<string, unknown>;
      const cp = {
        no: `CP-${this.ymd(e.at)}-${String(++this.seq).padStart(4, '0')}`, customer: ship.customer, order: ship.order, shipment: ship.no,
        part: ship.part, partName: ship.partName, type: e.data.type, qty: e.data.qty, opened: e.at, closed: null as number | null,
      };
      this.history?.complaint(line, cp);
      // the 8D report closes it some weeks later
      this.schedule({ at: e.at + rand(10, 30) * 86_400_000, kind: 'close', data: { line: line.id, cp } });
    } else {
      this.history?.complaint(line, { ...(e.data.cp as Record<string, unknown>), closed: e.at });
    }
  }

  step(dt: number) {
    this.advanceClock(dt);
    if (!this.follower) {
      this.venue?.step(dt, this.closed);
      this.depot?.step(dt);
      // a site without its own van takes deliveries as they arrive
      if (this.supplier && !this.trucks.some((t) => t.kind === 'in')) while (this.incoming.length && this.incoming[0].eta <= this.wall()) this.unload(this.incoming.shift()!, this.wh);
    }
    for (const line of this.lines) this.stepLine(line, dt);
    for (const g of this.agvs) this.stepAgv(g, dt);
    for (const t of this.trucks) this.stepTruck(t, dt);
    let p = 0;
    for (const a of this.assets.values()) {
      // a table or pitch has no telemetry of its own: the station it belongs to draws the power
      if (a.place) continue;
      this.stepTelemetry(a, dt);
      p += a.power;
    }
    this.powerKW = p;
    this.energyKWh += (p * dt) / 3600;
    this.costToday += ((p * dt) / 3600) * this.priceNow;

    if (this.repairs.length) this.stepRepairs();
    this.history?.step(dt);

    this.histAcc += dt;
    if (this.histAcc >= 1) {
      this.histAcc -= 1;
      if (!this.headless) for (const a of this.assets.values()) if (a.type !== 'table') this.pushHist(a);
      this.checkInventory();
      this.checkCold();
    }
  }

  /** Once a second: whether each cold-chain machine holds its goods cold enough. */
  private checkCold() {
    for (const line of this.lines) {
      for (const a of line.stations) {
        const hold = a.machine?.hold;
        if (hold === undefined) continue;
        this.cold[1]++;
        if (a.temp <= hold) this.cold[0]++;
      }
    }
  }

  /**
   * Steps only some lines, with logistics assumed to keep up (infeed full, outfeed collected) and
   * nothing else of the plant moving: a what-if run of a line costs a fraction of the plant.
   */
  stepLines(ids: Set<string>, dt: number) {
    this.advanceClock(dt);
    for (const line of this.lines) {
      if (!ids.has(line.id)) continue;
      line.infeed.stock = line.infeed.cap;
      line.outfeed.count = 0;
      this.stepLine(line, dt);
      for (const a of line.stations) this.stepTelemetry(a, dt);
      this.stepTelemetry(line.conveyor, dt);
    }
    if (this.repairs.length) this.stepRepairs();
    this.history?.step(dt);
    this.histAcc += dt;
    if (this.histAcc >= 1) {
      this.histAcc -= 1;
      this.checkInventory();
    }
  }

  /**
   * Leaves at most one flaw in a unit: likelier with a bad material lot, a worn tool, a tool not yet
   * at temperature, and on the night shift. An inspection downstream finds it, or the customer does.
   */
  private flaw(a: Asset, p: Product) {
    const t = a.tool;
    const worn = t ? Math.max(0, (t.used / t.life - 0.6) / 0.4) : 0;
    const cold = !!t && (a.sinceChange ?? 1e9) < (t.warm ?? 0);
    const night = this.night ? this.layout.calendar?.night?.flaws ?? 1 : 1;
    for (const f of a.machine!.flaws!) {
      // how far off the unit's last measured step (its heating) was, the way that makes this flaw likelier
      const off = f.process && p.dev !== undefined ? 1 + f.process.lo * Math.max(0, -p.dev) + f.process.hi * Math.max(0, p.dev) : 1;
      const r = f.rate * (f.material ? p.lf ?? 1 : 1) * (1 + (f.wear - 1) * worn * worn) * (cold ? f.cold : 1) * night * off;
      if (Math.random() < r) {
        p.flaw = f.type;
        return;
      }
    }
  }

  // One reading per finished unit. Wear and over-speed push the process off target, so
  // a neglected machine shows up first as drift on the chart, then as rejects.
  private measure(a: Asset, quiet = false, p?: Product): boolean {
    if (this.follower) return true;
    // A machine that reports its own measurements decides pass/fail itself.
    const lv = liveFields(a);
    if (lv && ('measure' in lv || 'mcount' in lv)) return a.reading?.ok ?? true;
    const m = a.measure!;
    const wear = 1 - a.health;
    const gauss = Math.sqrt(-2 * Math.log(1 - Math.random())) * Math.cos(2 * Math.PI * Math.random());
    // a worn tool pushes readings towards the limit over the last 40 % of its life
    const toolWear = a.tool ? Math.max(0, (a.tool.used / a.tool.life - 0.6) / 0.4) : 0;
    const mw = m.wear ?? { shift: 4, spread: 2.5 };
    let dev = gauss * m.sigma * (1 + wear * mw.spread) + m.drift * wear * m.sigma * mw.shift + m.drift * toolWear * toolWear * m.sigma * (a.tool?.drift ?? 0) + (a.speed - 1) * (m.speedBias ?? 0);
    // a machine running hot (worn, over speed, its cooling off) pushes the process the way wear does
    const s = a.spec;
    if (m.heat && isMachineSpec(s)) dev += m.drift * m.heat * m.sigma * Math.max(0, a.temp - (AMBIENT + s.runRise * (0.6 + 0.4 * a.speed))) / 10;
    // a guest who waited long scores lower
    if (m.wait && p?.w) dev += m.wait * (p.w / 600);
    if (m.abs) dev = Math.abs(dev);
    if (p) p.dev = dev / m.sigma;
    return this.record(a, m.target + dev, quiet);
  }

  /** Records one measured unit (simulated, or reported by the equipment: `measured`) and checks for drift. */
  private record(a: Asset, v: number, quiet = false, measured = false): boolean {
    const m = a.measure!;
    if (!quiet) {
      this.mcount.set(a.id, ((this.mcount.get(a.id) ?? 0) + 1) % 65536);
      if (this.readings && this.readings.length < 500) this.readings.push([a.id, Math.round(v * 1e4) / 1e4]);
    }
    const ok = (m.lo === undefined || v >= m.lo) && (m.hi === undefined || v <= m.hi);
    const h = a.hist.meas;
    h.push(v);
    if (h.length > 60) h.shift();
    a.reading = { v, ok, at: this.elapsed };
    if (quiet) return ok;
    if (!ok) a.rejects++;
    this.history?.measure(a, v, ok, measured);

    if (h.length >= 5) {
      const mean = h.slice(-5).reduce((x, y) => x + y, 0) / 5;
      const limit = mean >= m.target ? m.hi : m.lo;
      if (limit !== undefined) {
        const used = (mean - m.target) / (limit - m.target); // 0 on target, 1 at the limit
        const txt = `${m.label}最近 5 件均值 ${mean.toFixed(m.digits)} ${m.unit}，正向${limit === m.hi ? '上' : '下'}限漂移`;
        if (used > 0.6) this.raise(a, 'drift', 3, txt);
        else if (used < 0.4) this.clear(a, 'drift');
      }
    }
    return ok;
  }

  private pushHist(a: Asset) {
    const h = a.hist;
    const push = (arr: number[], v: number) => { arr.push(v); if (arr.length > HIST_LEN) arr.shift(); };
    if (isMachineSpec(a.spec)) {
      push(h.temp, a.temp); push(h.power, a.power); push(h.vib, a.vib);
    } else if (a.type === 'agv') {
      push(h.level, a.battery); push(h.power, a.power);
    } else if (a.type === 'buffer' || a.type === 'warehouse') {
      push(h.level, a.stock);
    } else {
      push(h.level, a.count);
    }
  }

  private ready(a: Asset) {
    return a.enabled && !a.fault && a.maint <= 0 && a.changing <= 0 && !(a.tool && a.tool.used >= a.tool.life);
  }

  private reject(line: Line, a: Asset, i: number) {
    const p = line.products[i];
    this.giveInv(p);
    line.scrap++;
    if (line.job) line.job.scrap++;
    this.events.push({ type: 'reject', line: line.id, asset: a.id, x: line.x0 + p.s, z: line.z, kind: p.kind });
    line.products.splice(i, 1);
  }

  private stepLine(line: Line, dt: number) {
    if (!line.job && !this.follower && !((line.noJobUntil ?? 0) > this.elapsed)) this.newJob(line);
    const cv = line.conveyor;
    const v = this.ready(cv) ? line.speed * cv.speed : 0;
    const st = line.stations;
    const P = line.products;
    let resort = false;

    // Release raw parts from the infeed buffer onto the belt; a venue lets the next group in from its door.
    line.spawnT -= dt;
    const last = P[P.length - 1];
    const venue = line.gate !== undefined ? this.venue : undefined;
    if (venue) {
      if (!this.follower && v > 0 && !this.closed && line.spawnT <= 0 && (!last || last.s > line.gap + 0.05)) {
        const got = venue.admit(line);
        if (got) {
          const p: Product = {
            id: `${line.id}-${++line.pid}`, s: 0, done: -1, proc: -1, t: 0, kind: line.layout.input, stall: 0,
            n: got.g.n, arr: got.g.at, w: this.elapsed - got.g.at, slot: got.place.place!.slot, spend: 0,
          };
          P.push(p);
          venue.seat(p, got.place);
          line.spawnT = 3;
          this.history?.released(line);
        }
      }
    } else if (v > 0 && !this.closed && !this.pause && line.infeed.stock > 0 && line.spawnT <= 0 && (line.job || this.follower) && (!last || last.s > line.gap + 0.05)) {
      if (!this.follower && (!line.lot || line.lot.left <= 0)) this.newLot(line);
      const lot = line.lot;
      if (lot) lot.left--;
      P.push({ id: `${line.id}-${++line.pid}`, s: 0, done: -1, proc: -1, t: 0, kind: line.layout.input, stall: 0, lot: lot?.no, sup: lot?.supplier, lf: lot?.factor });
      line.infeed.stock--;
      line.spawnT = line.spawn;
      this.history?.released(line);
    }

    // Front-most part first so each part can see the one ahead of it.
    for (let i = 0; i < P.length; i++) {
      const p = P[i];
      if (p.proc >= 0) {
        const a = st[p.proc];
        if (!this.ready(a)) continue;
        // how long a group stays at its table is the server's to know: a follower leaves it there
        if (this.follower && a.slots) continue;
        p.t += dt * a.speed * (a.pause || this.handoverUntil > this.elapsed ? this.crewPace(a) : 1);
        const need = p.need ?? a.cycle;
        a.progress = Math.min(1, p.t / need);
        if (p.t < need) continue;
        // inventory this step lends out: the unit waits here until there is enough
        if (a.take && !this.follower) {
          const want = a.perPerson ? (p.want ??= this.appetite(a.take, p.n ?? 1)) : a.take;
          const short = this.shortOf(want);
          if (short) {
            p.t = need;
            p.w = (p.w ?? 0) + dt;
            if (a.waitFor !== short.label) {
              a.waitFor = short.label;
              this.raise(a, 'inv', 3, `${short.label}不足，等待中`);
            }
            continue;
          }
          this.takeInv(p, want);
          p.want = undefined;
        }
        if (a.waitFor) {
          a.waitFor = undefined;
          this.clear(a, 'inv');
        }
        if (a.give) this.giveInv(p, a.give);
        if (a.tool) a.tool.used++;
        p.done = p.proc;
        p.proc = -1;
        p.stall = 0;
        if (a.slots) {
          // one of the units it holds got up: the place it had is cleared, the walkway order is restored below
          a.count = Math.max(0, a.count - 1);
          a.busy = a.busy === p ? P.find((q) => q !== p && q.proc === p.done) ?? null : a.busy;
          if (venue && p.slot !== undefined && p.done === line.gate) {
            const place = this.placeOf(line, p.slot);
            if (place) venue.vacate(place);
            p.slot = undefined;
          }
          resort = true;
        } else a.busy = null;
        a.progress = 0;
        a.cycles++;
        this.history?.cycle(a);
        if (a.makes) p.kind = a.makes;
        if (a.tool && !this.follower) {
          a.sinceChange = (a.sinceChange ?? 1e9) + 1;
          // the first pieces after a change go into setting the new tool up
          if ((a.setupLeft ?? 0) > 0) {
            a.setupLeft!--;
            this.history?.defect(line, a, '换模调试件', '首件调试', null, false, p);
            this.reject(line, a, i--);
            continue;
          }
        }
        if (a.machine?.flaws && !p.flaw && !this.follower) this.flaw(a, p);
        if (a.machine?.detects && !this.follower) {
          const d = a.machine.detects;
          const caught = !!p.flaw && d.types.includes(p.flaw) && Math.random() < d.catch;
          const m = a.measure;
          let v: number | null = null;
          if (m && !liveFields(a)?.measure) {
            const lim = m.hi ?? m.target * 4;
            v = caught ? lim * rand(1.15, 4) : m.target + Math.abs(Math.sqrt(-2 * Math.log(1 - Math.random())) * Math.cos(2 * Math.PI * Math.random())) * m.sigma;
            this.record(a, Math.min(v, caught ? v : lim * 0.95));
          }
          if (caught) {
            this.history?.defect(line, a, p.flaw!, m?.label ?? a.name, v, false, p);
            this.reject(line, a, i--);
            continue;
          }
        } else if (a.measure && !this.measure(a, false, p)) {
          const m = a.measure;
          const v = a.reading?.v ?? null;
          const low = v !== null && m.lo !== undefined && v < m.lo;
          const type = (low ? m.defects?.lo : m.defects?.hi) ?? `${m.label}超差`;
          this.history?.defect(line, a, type, m.label, v, m.rework, p);
          venue?.rated(false);
          // a guest who scored low still leaves through the door: it counts against the rating, nothing is scrapped
          if (m.rework || venue) {
            p.rework = true;
            continue;
          }
          this.reject(line, a, i--);
          continue;
        }
        else if (a.measure) venue?.rated(true);
        const rejectRate = a.machine?.rejectRate;
        if (rejectRate !== undefined && !a.measure && !this.follower) {
          const upstream = st.slice(0, p.done);
          const h = upstream.reduce((sum, u) => sum + u.health, 0) / Math.max(1, upstream.length);
          // worn upstream machines make more of what this check rejects, in proportion to its base rate
          const ok = Math.random() > rejectRate * (1 + (1 - h) * 4);
          a.verdict = { ok, at: this.elapsed };
          if (!ok) {
            this.history?.defect(line, a, a.machine?.defect ?? '外观不良', '外观', null, false, p);
            this.reject(line, a, i--);
          }
        }
        continue;
      }

      let maxS = line.len;
      // units held at a place (a table, a pitch) are off the walkway
      let ahead: Product | null = null;
      for (let j = i - 1; j >= 0; j--) {
        const q = P[j];
        if (q.proc >= 0 && st[q.proc].slots) continue;
        ahead = q;
        break;
      }
      if (ahead) maxS = Math.min(maxS, ahead.s - line.gap);
      const n = p.done + 1;
      const next = n < st.length ? st[n] : null;
      if (next) maxS = Math.min(maxS, next.s);

      const before = p.s;
      if (v > 0 && p.s < maxS) p.s = Math.min(p.s + v * dt, maxS);
      p.stall = p.s === before ? p.stall + dt : 0;

      if (next && p.s >= next.s - 1e-4 && this.ready(next) && (next.slots ? p.slot !== undefined || next.count < next.slots : !next.busy)) {
        if (next.slots) {
          next.count++;
          next.busy ??= p;
        } else next.busy = p;
        p.proc = n;
        p.t = 0;
        const pace = this.layout.pace ?? 0;
        p.need = this.follower ? undefined : this.stay(next, p) ?? (pace > 0
          ? next.cycle * (1 + Math.abs(Math.sqrt(-2 * Math.log(1 - Math.random())) * Math.cos(2 * Math.PI * Math.random())) * pace)
          : undefined);
      }
      if (!next && p.s >= line.len - 1e-4 && (venue || line.outfeed.count < line.outfeed.cap)) {
        if (!venue) line.outfeed.count++;
        line.good++;
        line.doneTimes.push(this.elapsed);
        this.history?.output(line, p);
        this.jobOutput(line, p);
        this.giveInv(p);
        venue?.left(p);
        P.splice(i--, 1);
      }
    }
    if (resort) {
      // walking units in order of how far along they are; at the same spot, those walking before those held
      const held = (q: Product) => q.proc >= 0 && !!st[q.proc].slots;
      for (let i = 1; i < P.length; i++) {
        const x = P[i];
        let j = i - 1;
        while (j >= 0 && (P[j].s < x.s || (P[j].s === x.s && held(P[j]) && !held(x)))) {
          P[j + 1] = P[j];
          j--;
        }
        P[j + 1] = x;
      }
    }

    st.forEach((a, idx) => {
      if (a.fault) a.state = 'fault';
      else if (a.changing > 0) a.state = 'changeover';
      else if (a.tool && a.tool.used >= a.tool.life && a.waitFor) a.state = 'blocked';
      else if (a.maint > 0) a.state = 'maint';
      else if (a.pause) a.state = 'stopped';
      else if (!a.enabled) a.state = 'stopped';
      else if (a.busy) a.state = a.waitFor ? 'blocked' : 'running';
      else {
        const stuck = P.some((p) => p.done === idx && Math.abs(p.s - a.s) < 0.02 && p.stall > 0.6);
        a.state = stuck ? 'blocked' : 'idle';
      }
    });
    cv.state = cv.fault ? 'fault' : cv.maint > 0 ? 'maint' : !cv.enabled ? 'stopped' : 'running';

    const inf = line.infeed;
    const out = line.outfeed;
    const w = this.layout.words;
    if (venue) {
      // the door: guests waiting outside, nobody stacks anything here
      inf.stock = line.layout.no === this.doorLine ? venue.queue.length : 0;
      inf.state = 'ok';
      out.state = 'ok';
    } else {
      if (!this.follower && !this.agvs.length) {
        // no vehicles inside: staff carry material from the store and finished units to the store
        if (inf.stock < inf.cap / 2 && this.wh.stock > 0) {
          const k = Math.min(this.wh.stock, inf.cap - inf.stock);
          this.wh.stock -= k;
          inf.stock += k;
        }
        if (out.count) {
          this.fg.count += out.count;
          out.count = 0;
        }
      }
      inf.state = inf.stock === 0 ? 'empty' : inf.stock < 8 ? 'low' : 'ok';
      if (inf.stock === 0) this.raise(inf, 'empty', 2, `${w.infeed}已空，${w.line}缺料`);
      else this.clear(inf, 'empty');
      out.state = out.count >= out.cap ? 'full' : 'ok';
      if (out.count >= out.cap) this.raise(out, 'full', 2, `${w.outfeed}已满，等待${w.vehicle}取货`);
      else this.clear(out, 'full');
    }

    const span = countSpan(line);
    while (line.doneTimes.length && line.doneTimes[0] < this.elapsed - span) line.doneTimes.shift();
  }

  private readonly logisticsHost: LogisticsHost = {
    ready: (a) => this.ready(a),
    trip: (a, text) => this.trip(a, text),
    unload: (d, by) => this.unload(d, by),
    refill: (truck) => this.refill(truck),
    planInbound: (after) => this.planInbound(after),
    lowConsumable: () => this.lowConsumable,
  };

  private readonly telemetryHost: TelemetryHost = {
    crew: (a) => this.crew(a),
    stepTool: (a, dt) => this.stepTool(a, dt),
    ready: (a) => this.ready(a),
    trip: (a, text) => this.trip(a, text),
    record: (a, v, quiet, measured) => this.record(a, v, quiet, measured),
    inv: (key) => this.inv(key),
    isNight: () => this.night,
  };

  private readonly stateHost: StateHost = {
    getAlarmSeq: () => this.alarmSeq,
    setAlarmSeq: (v) => { this.alarmSeq = v; },
    getRaised: () => this.raised,
    setRaised: (v) => { this.raised = v; },
    getRepairs: () => this.repairs,
    setRepairs: (v) => { this.repairs = v; },
    getLater: () => this.later,
    setLater: (v) => { this.later = v; },
    getSeq: () => this.seq,
    setSeq: (v) => { this.seq = v; },
    getToday: () => this.today,
    setToday: (v) => { this.today = v; },
    pretendDone: (line, from, to) => this.pretendDone(line, from, to),
    deliveryLoad: (every) => this.deliveryLoad(every),
    inv: (key) => this.inv(key),
  };

  private stepAgv(g: AgvState, dt: number) {
    runAgv(this, g, dt, this.logisticsHost);
  }

  private stepTruck(t: TruckState, dt: number) {
    runTruck(this, t, dt, this.logisticsHost);
  }

  private stepTelemetry(a: Asset, dt: number) {
    runTelemetry(this, a, dt, this.telemetryHost);
  }

  // ---------- inventory ----------

  private inv(key: string) {
    return this.inventory.find((i) => i.key === key);
  }

  /** The first item there is not enough of, if any. */
  shortOf(take: Record<string, number>) {
    for (const [k, n] of Object.entries(take)) {
      const it = this.inv(k);
      if (it && it.avail < n) return it;
    }
    return null;
  }

  /** What a group takes of each item: so much a person, more or less with appetite. */
  private appetite(take: Record<string, number>, n: number) {
    const out: Record<string, number> = {};
    for (const [k, each] of Object.entries(take)) out[k] = Math.max(1, Math.round(n * each * rand(0.7, 1.3)));
    return out;
  }

  /**
   * Seconds a unit stays at a station with slots: until the hour of the day it leaves at (check-out,
   * give or take an hour), or by the size of the group. Undefined: the usual cycle.
   */
  private stay(a: Asset, p: Product): number | undefined {
    if (a.until !== undefined) {
      const left = (((a.until * 3600 - this.clock) % 86_400) + 86_400) % 86_400;
      // the next time it comes round, and not within the first hours (who comes at 10 stays the night)
      return Math.max(a.cycle, (left < 4 * 3600 ? left + 86_400 : left) + rand(-0.75, 0.75) * 3600);
    }
    // seated after closing time (they came in just before): they eat up within half an hour
    if (a.bySize?.length && this.closed) return rand(600, 1800);
    if (a.bySize?.length) {
      const base = a.bySize[Math.min(a.bySize.length, p.n ?? 1) - 1];
      return base * (1 + Math.abs(Math.sqrt(-2 * Math.log(1 - Math.random())) * Math.cos(2 * Math.PI * Math.random())) * Math.max(0.15, this.layout.pace ?? 0));
    }
    return undefined;
  }

  /** The place of a line's station with slots that a slot number names. */
  placeOf(line: Line, slot: number) {
    return this.places.find((a) => a.place!.line === line.id && a.place!.slot === slot);
  }

  /** Uses up inventory for something that is not a unit on a line (a delivery order). */
  useInv(take: Record<string, number>) {
    for (const [k, n] of Object.entries(take)) {
      const it = this.inv(k);
      if (it) it.avail = Math.max(0, it.avail - n);
    }
  }

  private takeInv(p: Product, take: Record<string, number>) {
    for (const [k, n] of Object.entries(take)) {
      const it = this.inv(k);
      if (!it) continue;
      it.avail -= n;
      if (it.price) p.spend = (p.spend ?? 0) + n * it.price;
      if (it.kind === 'lend') {
        p.held ??= {};
        p.held[k] = (p.held[k] ?? 0) + n;
      }
    }
  }

  /** Returns what a unit was lent: the listed keys, or everything it still holds. */
  private giveInv(p: Product, keys?: string[]) {
    if (!p.held) return;
    for (const k of keys ?? Object.keys(p.held)) {
      const n = p.held[k];
      const it = this.inv(k);
      if (!n || !it) continue;
      it.avail = Math.min(it.cap, it.avail + n);
      delete p.held[k];
    }
  }

  private refill(truck: Asset) {
    const got: string[] = [];
    for (const it of this.inventory) {
      if (it.kind !== 'consume' || it.avail >= it.cap || it.lead) continue;
      const n = Math.min(it.refill, it.cap - it.avail);
      it.avail += n;
      got.push(`${it.label} +${n} ${it.unit}`);
    }
    if (got.length) this.note(truck, `补货：${got.join('，')}`, 'info');
  }

  /** a consumable the supply truck brings is running low (looked at once a second) */
  private lowConsumable = false;

  private checkInventory() {
    let low = false;
    for (const it of this.inventory) if (it.kind === 'consume' && !it.lead && it.avail <= it.cap * Math.max(0.3, it.low * 2)) low = true;
    this.lowConsumable = low;
    for (const it of this.inventory) {
      // bought to order: at the reorder point, `refill` more arrive after the lead time
      if (it.lead && it.avail <= Math.floor(it.cap * it.low) && !this.repairs.some(([k, , n]) => k === it.key && n)) {
        this.repairs.push([it.key, this.elapsed + it.lead * 3600, it.refill]);
        this.note(this.wh, `${it.label}低于订货点，采购 ${it.refill} ${it.unit}，约 ${Math.round(it.lead / 24)} 天到货`, 'info');
      }
      const code = `inv-${it.key}`;
      if (it.avail <= Math.floor(it.cap * it.low)) this.raise(this.wh, code, 3, `${it.label}可用只剩 ${it.avail} ${it.unit}（共 ${it.cap}）`);
      else this.clear(this.wh, code);
    }
  }

  // ---------- tooling (dies, cutters …) ----------

  private stepTool(a: Asset, dt: number) {
    const t = a.tool!;
    if (a.changing > 0) {
      a.changing -= dt;
      if (a.changing <= 0) {
        a.changing = 0;
        // the removed tool goes for reconditioning (a die is re-sunk) and comes back as a spare
        if (a.changeReason) {
          // a part-number change mounted that part's own tools: they keep their wear
          a.changeReason = undefined;
        } else {
          if (t.spare && t.repair && Math.random() < t.repair.rate) this.repairs.push([t.spare, this.elapsed + t.repair.hours * 3600]);
          t.used = 0;
        }
        a.setupLeft = t.setup ?? 0;
        a.sinceChange = 0;
        a.health = Math.min(1, a.health + 0.05);
        this.clear(a, 'tool');
        this.note(a, `${t.label}更换完成，寿命计数清零`, 'op');
      }
      return;
    }
    // equipment that reports its tool counter decides when to change it
    if (this.follower || liveFields(a)?.toolUsed !== undefined) return;
    const share = t.used / t.life;
    const limit = t.limit ?? 1;
    if (share >= limit * 0.9) this.raise(a, 'tool', 3, `${t.label}寿命 ${Math.round(share * 100)}%，准备更换（${t.used}/${t.life} 次）`);
    // at the planned change point the tool is changed as soon as the machine is free, with a spare
    // from stock; without a spare it keeps going until the end of its life
    if (share >= limit && !a.busy && !a.fault && (t.used >= t.life || !this.lacksSpare(t))) this.startChange(a);
  }

  private lacksSpare(t: NonNullable<Asset['tool']>) {
    const it = t.spare ? this.inv(t.spare) : undefined;
    return !!it && it.avail < 1;
  }

  private stepRepairs() {
    this.repairs = this.repairs.filter(([key, at, bought]) => {
      if (this.elapsed < at) return true;
      const it = this.inv(key);
      if (it) {
        it.avail = Math.min(it.cap, it.avail + (bought ?? 1));
        if (bought) this.note(this.wh, `${it.label}采购到货 ${bought} ${it.unit}`, 'info');
      }
      return false;
    });
  }

  private startChange(a: Asset): boolean {
    const t = a.tool!;
    if (t.spare) {
      const it = this.inv(t.spare);
      if (it && it.avail < 1) {
        if (a.waitFor !== it.label) {
          a.waitFor = it.label;
          this.raise(a, 'tool-spare', 2, `缺${it.label}，${t.label}到寿命无法更换`);
        }
        return false;
      }
      if (it) it.avail -= 1;
    }
    if (a.waitFor) {
      a.waitFor = undefined;
      this.clear(a, 'tool-spare');
    }
    a.changing = t.change;
    this.note(a, `开始更换${t.label}（已用 ${t.used} 次），约 ${Math.round(t.change / 60)} 分钟`, 'op');
    return true;
  }

  // ---------- shift crew ----------

  /**
   * What the people on shift do without being asked: the maintenance crew clears a fault a few
   * minutes after it happens (once the machine has cooled), and worn machines go in for planned
   * maintenance. Without this a plant that runs for hours ends up with every machine faulted.
   */
  private crew(a: Asset) {
    // equipment that reports its own state has its own crew
    if (this.follower || !a.spec?.faults || liveFields(a)) return;
    if (a.fault) {
      const rt = a.calib?.repair ?? a.machine?.upkeep.repair ?? [1, 3];
      a.repairAt ??= this.elapsed + rand(rt[0] * 60, rt[1] * 60);
      const hot = a.spec.trip !== undefined && a.temp > a.spec.trip - 4 && !cools(a.spec);
      if (this.elapsed >= a.repairAt && !hot) {
        const short = a.fault.text.startsWith('短停：');
        a.fault = null;
        a.repairAt = undefined;
        if (!short) a.health = Math.min(1, a.health + 0.15);
        this.clear(a, 'fault');
        this.note(a, short ? '操作工处理完毕，恢复生产' : '维修班组到场处理，故障已排除', 'op');
      }
      return;
    }
    a.repairAt = undefined;
    if (a.health < 0.45 && a.maint <= 0 && a.type === 'station') {
      const pt = a.machine?.upkeep.pmTime ?? [0.67, 1.5];
      a.maint = rand(pt[0] * 60, pt[1] * 60);
      this.note(a, `健康度 ${(a.health * 100).toFixed(0)}%，班组安排计划维护`, 'op');
    }
  }

  // ---------- alarms & log ----------

  private trip(a: Asset, text: string) {
    if (a.fault || this.follower) return;
    a.fault = { text, at: this.clock };
    this.raise(a, 'fault', 1, text);
    this.events.push({ type: 'fault', asset: a.id });
  }

  raise(a: Asset, code: string, prio: Alarm['prio'], text: string) {
    if (this.follower) return;
    const key = `${a.id} ${code}`;
    if (this.raised.has(key)) return;
    this.raised.add(key);
    const al: Alarm = { id: this.alarmSeq++, asset: a.id, code, prio, text, at: this.clock, active: true, acked: false };
    this.alarms.unshift(al);
    this.note(a, text, 'alarm', prio);
    if (this.alarms.length > 160) {
      let idx = this.alarms.length - 1;
      while (idx >= 0 && !(!this.alarms[idx].active && this.alarms[idx].acked)) idx--;
      if (idx >= 0) this.alarms.splice(idx, 1);
    }
  }

  clear(a: Asset, code: string) {
    if (this.follower) return;
    if (!this.raised.delete(`${a.id} ${code}`)) return;
    for (const al of this.alarms) {
      if (al.asset === a.id && al.code === code && al.active) {
        al.active = false;
        al.clearedAt = this.clock;
      }
    }
  }

  note(a: Asset, text: string, kind: LogEntry['kind'] = 'info', prio = 0) {
    if (this.follower) return;
    this.log.unshift({ at: this.clock, asset: a.id, text, kind, prio });
    if (this.log.length > 300) this.log.pop();
  }

  activeAlarms() {
    return this.alarms.filter((x) => x.active || !x.acked);
  }

  /** A quality alarm from what a person wrote down (a value out of spec, an 异常 answer); text "" clears it. */
  alert(id: string, code: string, text: string): boolean {
    const a = this.assets.get(id);
    if (!a) return false;
    if (text) this.raise(a, code, 3, text);
    else this.clear(a, code);
    return true;
  }

  ack(id: number) {
    const al = this.alarms.find((x) => x.id === id);
    if (al && !al.acked) {
      al.acked = true;
      this.note(this.assets.get(al.asset)!, `确认报警：${al.text}`, 'op');
    }
  }

  ackAll() {
    for (const al of this.alarms) al.acked = true;
  }

  // ---------- commands (the only write path from the UI) ----------

  command(id: string, cmd: Command, arg?: number): CommandResult {
    const a = this.assets.get(id);
    if (!a) return { ok: false, msg: `找不到设备 ${id}` };
    switch (cmd) {
      case 'start':
        if (a.fault) return { ok: false, msg: `${id} 处于故障状态，先复位再启动` };
        a.enabled = true;
        this.note(a, '操作员启动', 'op');
        return { ok: true, msg: `${id} 已启动` };
      case 'stop':
        a.enabled = false;
        this.note(a, '操作员停止', 'op');
        return { ok: true, msg: `${id} 已停止` };
      case 'speed':
        a.speed = clamp(arg ?? 1, 0.5, 1.5);
        this.note(a, `速度设定为 ${Math.round(a.speed * 100)}%`, 'op');
        return { ok: true, msg: `${id} 速度 ${Math.round(a.speed * 100)}%` };
      case 'reset':
        if (!a.fault) return { ok: false, msg: `${id} 没有需要复位的故障` };
        if (a.spec?.trip && a.temp > a.spec.trip - 4 && !cools(a.spec)) {
          return { ok: false, msg: `${id} 温度 ${a.temp.toFixed(0)}°C 仍偏高，冷却到 ${a.spec.trip - 4}°C 以下再复位` };
        }
        if (a.type === 'agv' && a.battery < 10) a.battery = 40; // swapped battery
        a.fault = null;
        this.clear(a, 'fault');
        this.note(a, '故障复位', 'op');
        return { ok: true, msg: `${id} 已复位` };
      case 'maint':
        if (a.maint > 0) {
          a.maint = 0;
          this.note(a, '结束维护', 'op');
          return { ok: true, msg: `${id} 结束维护` };
        }
        a.maint = 25;
        if (a.fault) { a.fault = null; this.clear(a, 'fault'); }
        this.note(a, '进入维护', 'op');
        return { ok: true, msg: `${id} 进入维护，约 25 秒` };
      case 'fault':
        if (a.fault) return { ok: false, msg: `${id} 已处于故障状态` };
        if (!a.spec?.faults) return { ok: false, msg: `${id} 不支持故障演练` };
        this.trip(a, `${pick(a.spec.faults)}（模拟）`);
        return { ok: true, msg: `已向 ${id} 注入故障` };
      case 'retool':
        if (!a.tool) return { ok: false, msg: `${id} 没有可更换的工装` };
        if (a.changing > 0) return { ok: false, msg: `${id} 正在更换${a.tool.label}` };
        if (a.busy) return { ok: false, msg: `${id} 正在加工，等这一件完成再换` };
        return this.startChange(a) ? { ok: true, msg: `${id} 开始更换${a.tool.label}` } : { ok: false, msg: `${id} 缺备件，无法更换${a.tool.label}` };
      case 'toollimit': {
        if (!a.tool) return { ok: false, msg: `${id} 没有工装` };
        const v = clamp(arg ?? 1, 0.3, 1);
        a.tool.limit = v;
        this.note(a, `${a.tool.label}计划更换点设为寿命的 ${Math.round(v * 100)}%（${Math.round(a.tool.life * v)} 次）`, 'op');
        return { ok: true, msg: `${id} ${a.tool.label}在 ${Math.round(v * 100)}% 寿命时更换` };
      }
      case 'restock':
        a.stock = Math.min(a.cap, a.stock + 400);
        this.note(a, `${this.layout.words.raw}入库 400 件`, 'op');
        return { ok: true, msg: `${this.layout.words.raw}入库 400 件` };
      case 'ship':
        this.note(a, `${this.layout.words.goods}发运 ${a.count} ${this.layout.unit}`, 'op');
        a.count = 0;
        return { ok: true, msg: `${this.layout.words.goods}已发运` };
    }
  }

  // ---------- values from equipment (MQTT / Modbus TCP / OPC UA via the server) ----------

  /**
   * Applies one field reported by real equipment. Continuous values (temp, power, vib) replace
   * the simulated ones while fresh; state changes go through the same paths operators use.
   */
  ingest(id: string, field: string, value: number | string | boolean, src: string): boolean {
    return ingestField(this, id, field, value, src, this.telemetryHost);
  }

  // ---------- running as the equipment (device emulator) ----------

  /** Measured units waiting to be published, when this plant plays the equipment. */
  private readings: [string, number][] | null = null;
  private mcount = new Map<string, number>();

  /** Makes this plant keep a queue of measured units for publishing. */
  playEquipment() {
    this.readings = [];
  }

  /** Machines with thermal/power behaviour, in a fixed order both sides of a protocol agree on. */
  machines(): Asset[] {
    return [...this.assets.values()].filter((a) => isMachineSpec(a.spec));
  }

  /** What the equipment reports right now, plus units measured since the last call. */
  telemetry() {
    const r = (v: number, d = 100) => Math.round(v * d) / d;
    const machines = this.machines().map((a) => {
      const code = a.fault ? (a.spec?.faults?.indexOf(a.fault.text.replace('（模拟）', '')) ?? -1) + 1 || 99 : 0;
      return {
        id: a.id, state: a.fault ? 'fault' : a.state, fault: a.fault?.text ?? '', faultCode: code,
        temp: r(a.temp, 10), power: r(a.power, 10), vib: r(a.vib), speed: r(a.speed), health: r(a.health, 1000),
        mcount: this.mcount.get(a.id) ?? 0, lastMeasure: a.reading?.v ?? 0, measured: !!a.measure,
        toolUsed: a.tool?.used ?? 0, toolLife: a.tool?.life ?? 0,
      };
    });
    const readings = this.readings ? this.readings.splice(0) : [];
    const vehicles = this.agvs.map((g) => ({
      id: g.asset.id, x: r(g.x), z: r(g.z), heading: r(g.heading, 1000), battery: r(g.asset.battery, 10), task: g.asset.task, state: g.asset.state,
    }));
    const inventory = this.inventory.map((i) => ({ key: i.key, avail: i.avail, cap: i.cap }));
    return { machines, readings, vehicles, inventory };
  }

  /** Vehicles in protocol order. */
  vehicles(): Asset[] {
    return this.agvs.map((g) => g.asset);
  }

  /** A compact picture of the plant for the server (MCP tools read it). */
  snapshot() {
    return buildSnapshot(this);
  }

  // ---------- replication (server → browsers) ----------

  /** Everything a follower needs to match this plant; drains the event queue unless told not to. */
  exportState(drain = true): PlantState {
    return exportPlantState(this, this.stateHost, drain);
  }

  // ---------- persistence (server restarts) ----------

  /** Identifies the plant's structure; saved state only applies to the same structure. */
  fingerprint(): string {
    return plantFingerprint(this);
  }

  /**
   * Everything needed to carry on after a restart. The short trend buffers are left out (they
   * refill within minutes); SPC readings, which take much longer to accumulate, are kept.
   */
  saveState(): SavedPlant {
    return savePlantState(this, this.stateHost);
  }

  /**
   * A state an outside system reported for a place (a camera, the POS, a waiter's phone): the twin
   * shows it and seats no simulated guests there while the reports are recent. A report older than
   * the one in force is ignored here (the server keeps it). False for no such place.
   */
  reportPlace(id: string, state: string, people: number, sinceMs: number, src: string): boolean {
    const a = this.assets.get(id);
    if (!a?.place || !['free', 'occupied', 'reserved', 'cleaning'].includes(state)) return false;
    const prev = a.live?.f.since;
    if (reported(a) && typeof prev === 'number' && sinceMs < prev) return true;
    a.live = { src, at: Date.now(), f: { state, people, since: sinceMs } };
    const since = (sinceMs - this.epoch) / 1000;
    if (this.venue) this.venue.report(a, state, people, since);
    else {
      a.state = state as AssetState;
      a.count = state === 'occupied' ? people : 0;
      a.since = since;
    }
    return true;
  }

  /** Carries on from a saved state; false (and nothing changed) if the plant's structure differs. */
  restoreState(saved: SavedPlant): boolean {
    return restorePlantState(this, saved, this.stateHost);
  }

  /** Adopts the server's state; local motion continues from here until the next frame. */
  importState(s: PlantState) {
    importPlantState(this, s, this.stateHost);
  }

  // ---------- derived ----------

  /** Seconds of the line's counting window spent in planned stops (meal breaks, closed hours). */
  private paused(line: Line, span: number) {
    const from = this.elapsed - span;
    let s = 0;
    while (line.pauses.length && line.pauses[0][1] < from) line.pauses.shift();
    for (const [a, b] of line.pauses) s += Math.max(0, Math.min(b, this.elapsed) - Math.max(a, from));
    return s;
  }

  lineKpi(line: Line): LineKpi {
    const span = countSpan(line);
    const tp = (line.doneTimes.length * 3600) / span; // parts per hour over the counting window
    // performance over the time the line was meant to run: planned stops are not losses
    const open = span - this.paused(line, span);
    const perf = open < 300 ? 0 : Math.min(1, (line.doneTimes.length * Math.max(...line.stations.map((s) => s.cycle))) / open);
    const avail = line.stations.reduce((s, a) => s + a.avail, 0) / line.stations.length;
    const quality = line.good / Math.max(1, line.good + line.scrap);
    const measured = line.stations.filter((a) => liveFields(a)).length / line.stations.length;
    return { tp, perf, avail, quality, oee: avail * perf * quality, good: line.good, scrap: line.scrap, measured };
  }

  kpis(): Kpis {
    const per = this.lines.map((l) => this.lineKpi(l));
    const avg = (k: keyof LineKpi) => per.reduce((s, x) => s + x[k], 0) / per.length;
    const good = per.reduce((s, x) => s + x.good, 0);
    const scrap = per.reduce((s, x) => s + x.scrap, 0);
    const stations = this.lines.reduce((n, l) => n + l.stations.length, 0);
    return {
      lines: per,
      measured: this.lines.reduce((n, l, i) => n + per[i].measured * l.stations.length, 0) / Math.max(1, stations),
      oee: avg('oee'), avail: avg('avail'), perf: avg('perf'), quality: good / Math.max(1, good + scrap),
      tp: per.reduce((s, x) => s + x.tp, 0), good, scrap,
      power: this.powerKW, energy: this.energyKWh, span: Math.max(...this.lines.map(countSpan)), cost: this.costToday, price: this.price(),
    };
  }
}

/** Ties a company's plants together: a plant whose config names the one that keeps it stocked gets its deliveries. */
export function linkPlants(plants: PlantSim[]) {
  for (const p of plants) {
    const sup = p.layout.supply;
    if (!sup) continue;
    const from = plants.find((x) => x.layout.id === sup.from);
    if (!from || from === p) continue;
    from.depot ??= new Depot(from);
    from.depot.outlets.push(p);
    p.supplier = from;
  }
  for (const p of plants) p.depot?.seed();
}
