// Internal and external fleet logistics simulation: AGVs / forklifts and inbound / outbound trucks.
import type { PlantSim } from './plant';
import type { AgvState, Asset, Delivery, TruckState } from './types';
import { clamp, hhmm, liveFields, pick, rand } from './util';

export interface LogisticsHost {
  ready(a: Asset): boolean;
  trip(a: Asset, text: string): void;
  unload(d: Delivery, by: Asset): void;
  refill(truck: Asset): void;
  planInbound(after: number): void;
  lowConsumable(): boolean;
}

export function stepAgv(sim: PlantSim, g: AgvState, dt: number, host: LogisticsHost) {
  const a = g.asset;
  const spec = a.spec!;
  a.vel = 0;
  // A located vehicle (GPS / UWB / the fleet system) drives to where it was reported.
  const lv = liveFields(a);
  if (lv && typeof lv.x === 'number' && typeof lv.z === 'number') {
    const dx = lv.x - g.x;
    const dz = lv.z - g.z;
    const dist = Math.hypot(dx, dz);
    const k = 1 - Math.exp(-dt * 2.5);
    g.x += dx * k;
    g.z += dz * k;
    if (dist > 0.05) g.heading = typeof lv.heading === 'number' ? lv.heading : Math.atan2(dz, dx);
    a.vel = (dist * k) / Math.max(dt, 1e-3);
    a.state = a.vel > 0.1 ? 'moving' : 'waiting';
    a.power = a.vel > 0.1 ? spec.pRun! : spec.pIdle!;
    if (!sim.follower) leftDock(sim, g, lv.x, lv.z);
    return;
  }
  if (!host.ready(a)) {
    a.state = a.fault ? 'fault' : a.maint > 0 ? 'maint' : 'stopped';
    a.power = a.maint > 0 ? 0 : 0.05;
    return;
  }

  if (g.mode === 'dwell') {
    g.dwell -= dt;
    a.battery = Math.min(100, a.battery + dt * 0.3); // opportunity charging at docks
    a.state = g.waiting ? 'waiting' : 'handling';
    a.power = spec.pIdle!;
    if (g.dwell <= 0) {
      if (g.waiting) agvAct(sim, g);
      else { g.mode = 'move'; g.idx = (g.idx + 1) % g.route.length; }
    }
    return;
  }

  const wp = g.route[g.idx];
  const dx = wp.x - g.x;
  const dz = wp.z - g.z;
  const dist = Math.hypot(dx, dz);
  a.state = 'moving';
  a.power = spec.pIdle!;
  if (dist < 0.01) {
    g.x = wp.x;
    g.z = wp.z;
    if (wp.act) {
      g.waitedT = 0;
      agvAct(sim, g);
    } else g.idx = (g.idx + 1) % g.route.length;
    return;
  }

  // Pivot on the spot, then drive straight: how tape-guided AGVs actually move.
  const want = Math.atan2(dz, dx);
  const diff = Math.atan2(Math.sin(want - g.heading), Math.cos(want - g.heading));
  const turn = 1.8 * a.speed * dt;
  if (Math.abs(diff) > 0.02) {
    g.heading += clamp(diff, -turn, turn);
    a.power = spec.pIdle! + 0.6;
    if (Math.abs(diff) > 0.15) return;
  }
  const vmax = 1.3 * a.speed;
  const vel = Math.min(vmax, dist * 1.4 + 0.15);
  const d = Math.min(dist, vel * dt);
  g.x += (dx / dist) * d;
  g.z += (dz / dist) * d;
  a.vel = vel;
  a.power = spec.pIdle! + spec.pRun! * (vel / vmax);
  a.battery = Math.max(0, a.battery - dt * 0.045 * a.speed);
  g.task = agvTask(sim, g);
  a.task = g.task;

  if (Math.random() < dt / 5200) host.trip(a, pick(spec.faults!));
  if (a.battery < 5) host.trip(a, '电量耗尽');
}

export function stepTruck(sim: PlantSim, t: TruckState, dt: number, host: LogisticsHost) {
  const a = t.asset;
  a.vel = 0;
  if (!host.ready(a)) {
    a.state = a.fault ? 'fault' : a.maint > 0 ? 'maint' : 'stopped';
    return;
  }
  const w = sim.layout.words;
  if (t.phase === 'away') {
    a.state = 'away';
    t.wait -= dt;
    if (sim.follower) return;
    let needed: boolean;
    let idle: string;
    if (t.vehicle === 'rider') {
      needed = sim.fg.count > 0;
      idle = '等单';
    } else if (t.kind === 'in' && sim.supplier) {
      // the depot's van: comes when a delivery round is due here
      const d = sim.incoming[0];
      needed = !!d && d.eta - 25_000 <= sim.wall();
      idle = d ? `${d.no} 预计 ${hhmm(((d.eta + 8 * 3600_000) % 86_400_000) / 1000)} 到店` : '没有在途配送';
    } else if (t.kind === 'out' && sim.depot) {
      needed = !!t.go;
      idle = '等下一趟配送';
    } else if (t.kind === 'in' && sim.inbound) {
      needed = sim.wall() >= sim.inbound.at;
      idle = `下一车${w.raw}预计 ${hhmm(((sim.inbound.at + 8 * 3600_000) % 86_400_000) / 1000)} 到`;
    } else {
      // material in: when the store has room, or a consumable runs low (charcoal, meat sets …)
      needed = t.kind === 'in'
        ? sim.wh.stock < sim.wh.cap - 500 || host.lowConsumable()
        : sim.fg.count >= 30;
      idle = t.kind === 'in' ? `待命：${w.raw}库位已满` : `待命：${w.goods}不足 30 ${sim.layout.unit}`;
    }
    // a vehicle sent by a schedule says when that is; the others count down to their next round
    const scheduled = t.vehicle === 'rider' || (t.kind === 'in' && sim.supplier) || (t.kind === 'out' && sim.depot) || (t.kind === 'in' && sim.inbound);
    a.task = needed ? '' : scheduled || t.wait <= 0 ? idle : `预计 ${Math.ceil(t.wait)} 秒后到达`;
    if (t.wait <= 0 && needed) {
      t.phase = 'drive';
      t.idx = 1;
      t.x = t.route[0].x;
      t.z = t.route[0].z;
      t.heading = Math.atan2(t.route[1].z - t.z, t.route[1].x - t.x);
      t.load = t.kind === 'in' ? (sim.inbound?.load ?? 400) : 0;
    }
    return;
  }
  if (t.phase === 'dock') {
    a.state = 'handling';
    t.dock += dt;
    if (sim.follower) return;
    if (t.vehicle === 'rider') {
      if (!t.load) t.load = sim.venue?.pickUp(3) ?? 0;
      a.task = `取走 ${t.load} 单外卖`;
      if (t.dock > 12) {
        truckDone(sim, t, `取走 ${t.load} 单外卖`);
        t.load = 0;
      }
    } else if (t.kind === 'in' && sim.supplier) {
      a.task = '卸货上架';
      if (t.dock > 20) {
        const d = sim.incoming.shift();
        if (d) host.unload(d, a);
        truckDone(sim, t, '卸货完成');
      }
    } else if (t.kind === 'out' && sim.depot) {
      a.task = '冷链装车';
      if (t.dock > 30) {
        t.go = false;
        truckDone(sim, t, '装车完成，出发配送');
      }
    } else if (t.kind === 'in') {
      // a truck is emptied in about 20 s however much it brought (a 400-piece one in 22)
      const n = Math.min(t.load, Math.max(0, sim.wh.cap - sim.wh.stock), Math.ceil(Math.max(400 / 22, (sim.inbound?.load ?? 0) / 20) * dt));
      sim.wh.stock += n;
      t.load -= n;
      a.task = `卸货入库，剩余 ${t.load} 件`;
      if (t.load <= 0 || t.dock > 30) {
        truckDone(sim, t, `卸货完成，${w.raw}入库`);
        host.refill(t.asset);
        if (sim.inbound) host.planInbound(sim.inbound.due);
      }
    } else {
      const n = Math.min(sim.fg.count, Math.ceil((120 / 22) * dt), 120 - t.load);
      sim.fg.count -= n;
      t.load += n;
      a.task = `装车 ${t.load} ${sim.layout.unit}`;
      if (t.load >= 120 || sim.fg.count === 0 || t.dock > 30) truckDone(sim, t, `装车 ${t.load} ${sim.layout.unit}，发运`);
    }
    return;
  }

  const wp = t.route[t.idx];
  const dx = wp.x - t.x;
  const dz = wp.z - t.z;
  const dist = Math.hypot(dx, dz);
  a.state = 'moving';
  a.task = t.phase === 'leave' ? '离开' : t.vehicle === 'rider' ? '来取外卖' : t.kind === 'in' ? (sim.supplier ? '配送到店' : `进厂送${w.raw}`) : '进场提货';
  if (dist < 0.3) {
    if (wp.act === 'dock' && t.phase === 'drive') {
      t.phase = 'dock';
      t.dock = 0;
      sim.note(a, '到达卸货口', 'info');
      return;
    }
    t.idx++;
    if (t.idx >= t.route.length) {
      t.phase = 'away';
      t.wait = t.vehicle === 'rider' ? rand(20, 150) : t.kind === 'in' ? 140 : 110;
    }
    return;
  }
  const want = Math.atan2(dz, dx);
  const diff = Math.atan2(Math.sin(want - t.heading), Math.cos(want - t.heading));
  t.heading += clamp(diff, -1, 1) * Math.min(1, dt * 2.2);
  const v = Math.min(9 * a.speed, dist * 0.9 + 1.5) * (Math.abs(diff) > 0.6 ? 0.4 : 1);
  // Within one step of the waypoint: arrive. With coarse steps (an unwatched plant, a backfill)
  // the heading lag would otherwise keep the truck circling a waypoint it never quite reaches.
  if (dist <= v * dt) {
    t.x = wp.x;
    t.z = wp.z;
    t.heading = want;
    a.vel = v;
    return;
  }
  const d = Math.min(dist, v * dt);
  t.x += Math.cos(t.heading) * d;
  t.z += Math.sin(t.heading) * d;
  // Pull back onto the path so heading lag never lets the truck drift off the road.
  t.x += (dx / dist) * d * 0.15;
  t.z += (dz / dist) * d * 0.15;
  a.vel = v;
}

function truckDone(sim: PlantSim, t: TruckState, text: string) {
  sim.note(t.asset, text, 'info');
  t.phase = 'leave';
  t.idx++;
}

function agvTask(sim: PlantSim, g: AgvState): string {
  const wp = g.route[g.idx];
  const line = wp.line ? sim.lineById[wp.line] : null;
  if (wp.act === 'load') return '回库取料';
  if (wp.act === 'drop') return `送料至 ${line!.infeed.id}`;
  if (wp.act === 'pick') return `前往 ${line!.outfeed.id} 取货`;
  if (wp.act === 'deliver') return g.cargo ? `${sim.layout.words.goods}送至 ${sim.fg.id}` : '返回待命点';
  return g.task;
}

/**
 * The material a located vehicle handled at a dock moves in the twin when it drives off: the
 * twin's lines still draw from and fill their own buffers.
 */
function leftDock(sim: PlantSim, g: AgvState, x: number, z: number) {
  const at = g.route.findIndex((wp) => wp.act && Math.hypot(wp.x - x, wp.z - z) < 0.4);
  const was = g.dock ?? -1;
  if (at === was) return;
  g.dock = at;
  if (was < 0) return;
  const wp = g.route[was];
  const line = wp.line ? sim.lineById[wp.line] : null;
  if (wp.act === 'load' && !g.cargo && sim.wh.stock >= 20) {
    sim.wh.stock -= 20;
    g.cargo = { kind: 'raw', n: 20 };
  } else if (wp.act === 'drop' && g.cargo?.kind === 'raw') {
    line!.infeed.stock = Math.min(line!.infeed.cap, line!.infeed.stock + g.cargo.n);
    g.cargo = null;
  } else if (wp.act === 'pick' && !g.cargo && line!.outfeed.count > 0) {
    g.cargo = { kind: 'fg', n: line!.outfeed.count };
    line!.outfeed.count = 0;
  } else if (wp.act === 'deliver' && g.cargo?.kind === 'fg') {
    sim.fg.count += g.cargo.n;
    g.cargo = null;
  }
}

function agvAct(sim: PlantSim, g: AgvState) {
  const wp = g.route[g.idx];
  const line = wp.line ? sim.lineById[wp.line] : null;
  const set = (task: string) => { g.task = task; g.asset.task = task; };
  const wait = (s: number, task: string) => { g.mode = 'dwell'; g.waiting = true; g.dwell = s; g.waitedT += s; set(task); };
  const work = (s: number, task: string) => { g.mode = 'dwell'; g.waiting = false; g.dwell = s; set(task); };

  switch (wp.act) {
    case 'load':
      if (g.cargo) return work(0.1, '');
      if (line!.infeed.stock + 20 > line!.infeed.cap) return wait(2, `待命：${line!.infeed.id} 库存充足`);
      if (sim.wh.stock < 20) return wait(2, `待命：${sim.layout.words.raw}库存不足`);
      sim.wh.stock -= 20;
      g.cargo = { kind: 'raw', n: 20 };
      return work(4, `装载${sim.layout.words.raw}`);
    case 'drop':
      if (g.cargo) line!.infeed.stock += g.cargo.n;
      g.cargo = null;
      return work(3, `卸料至 ${line!.infeed.id}`);
    case 'pick': {
      const n = line!.outfeed.count;
      if (n < Math.min(8, line!.outfeed.cap) && !(g.waitedT > 40 && n > 0)) return wait(2, `等待 ${line!.outfeed.id} ${sim.layout.words.goods}`);
      line!.outfeed.count = 0;
      g.cargo = { kind: 'fg', n };
      return work(4, `取走 ${n} ${sim.layout.unit}${sim.layout.words.goods}`);
    }
    case 'deliver': {
      const had = g.cargo;
      if (had) sim.fg.count += had.n;
      g.cargo = null;
      return work(had ? 3 : 0.1, had ? `卸下 ${had.n} ${sim.layout.unit}${sim.layout.words.goods}` : '');
    }
    default:
      return work(0.1, '');
  }
}
