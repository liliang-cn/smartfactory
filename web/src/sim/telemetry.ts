// Equipment thermal / power / vibration / wear telemetry and live field ingestion.
import type { PlantSim } from './plant';
import type { Asset, InventoryState } from './types';
import { AMBIENT, clamp, cools, ema, falsy, isMachineSpec, liveFields, pick, rand, truthy } from './util';

export interface TelemetryHost {
  crew(a: Asset): void;
  stepTool(a: Asset, dt: number): void;
  ready(a: Asset): boolean;
  trip(a: Asset, text: string): void;
  record(a: Asset, v: number, quiet?: boolean, measured?: boolean): boolean;
  inv(key: string): InventoryState | undefined;
  isNight(): boolean;
}

export function stepTelemetry(sim: PlantSim, a: Asset, dt: number, host: TelemetryHost) {
  host.crew(a);
  if (a.tool) host.stepTool(a, dt);
  const s = a.spec;
  if (a.maint > 0) {
    a.maint -= dt;
    a.health = Math.min(1, a.health + dt * 0.03);
    if (a.maint <= 0) {
      a.maint = 0;
      a.health = 1;
      sim.note(a, '维护完成，健康度恢复至 100%', 'op');
    }
  }

  if (a.type === 'agv') {
    if (a.battery < 18) sim.raise(a, 'battery', 3, `电量低 ${a.battery.toFixed(0)}%`);
    else if (a.battery > 25) sim.clear(a, 'battery');
    return;
  }
  if (a.type === 'warehouse') {
    a.state = a.stock < 300 ? 'low' : 'ok';
    if (a.stock < 300) sim.raise(a, 'low', 3, `${sim.layout.words.raw}库存低于 300 件，当前 ${a.stock}`);
    else sim.clear(a, 'low');
    return;
  }
  if (!isMachineSpec(s)) return;

  const running = a.state === 'running';
  const on = host.ready(a);
  // a station with slots works as hard as it is full (cookers on at the tables that have guests)
  const load = a.slots ? Math.min(1, a.count / a.slots) : 1;
  let target = AMBIENT;
  if (on) target += (running ? s.idleRise + (s.runRise - s.idleRise) * load : s.idleRise) * (0.6 + 0.4 * a.speed) + (1 - a.health) * (s.wear ?? 18);
  const k = ema(dt, s.tau ?? 40);
  a.temp += (target - a.temp) * k;
  // the model without its noise: what it predicts, to hold against what was measured
  const vibModel = running ? s.vib * (0.7 + 0.3 * a.speed) * (1 + (1 - a.health) * 2.5) : on ? s.vib * 0.06 : 0;
  const powerModel = on ? s.pIdle + (running ? s.pRun * a.speed * load : 0) : a.maint > 0 ? 0 : 0.1;
  // the same draws as always, so a seeded run (what-if) plays out as before
  a.vib = running ? vibModel * rand(0.9, 1.1) : on ? vibModel * rand(0.8, 1.2) : 0;
  a.power = on ? powerModel * rand(0.96, 1.04) : powerModel;
  // Measured values win over the model; alarms and wear below then run on the real numbers.
  const lv = liveFields(a);
  if (lv) {
    // The model's prediction for what the machine says it is doing (its state word, when it
    // sends one): the parameters are judged, not the twin's guess of when a part is there.
    const ds = typeof lv.state === 'string' ? lv.state : undefined;
    const mRun = ds !== undefined ? ds === 'running' : running;
    const mOn = ds !== undefined ? ds === 'running' || ds === 'idle' || ds === 'blocked' : on;
    let mTarget = AMBIENT;
    if (mOn) mTarget += (mRun ? s.runRise : s.idleRise) * (0.6 + 0.4 * a.speed) + (1 - a.health) * (s.wear ?? 18);
    const mPower = mOn ? s.pIdle + (mRun ? s.pRun * a.speed : 0) : ds === 'maint' ? 0 : 0.1;
    const mVib = mRun ? s.vib * (0.7 + 0.3 * a.speed) * (1 + (1 - a.health) * 2.5) : mOn ? s.vib * 0.06 : 0;
    // the model keeps its own temperature alongside, from where the machine first reported
    const measured = typeof lv.temp === 'number' ? lv.temp : undefined;
    a.shadow ??= { temp: measured ?? a.temp };
    a.shadow.temp += (mTarget - a.shadow.temp) * k;
    if (!sim.headless) {
      const tol = { temp: Math.max(2, 0.05 * (s.runRise || 10)), power: Math.max(0.5, 0.1 * (s.pIdle + s.pRun)), vib: Math.max(0.3, 0.15 * s.vib) };
      const add = (f: 'temp' | 'power' | 'vib', model: number, v: unknown) => {
        if (typeof v !== 'number' || !Number.isFinite(v)) return;
        const e = model - v;
        const r = ((a.resid ??= {})[f] ??= { s: 0, sum: 0, abs: 0, ok: 0 });
        r.s += dt;
        r.sum += e * dt;
        r.abs += Math.abs(e) * dt;
        if (Math.abs(e) <= tol[f]) r.ok += dt;
      };
      add('temp', a.shadow.temp, lv.temp);
      add('power', mPower, lv.power);
      add('vib', mVib, lv.vib);
    }
    if (typeof lv.temp === 'number') a.temp = lv.temp;
    if (typeof lv.power === 'number') a.power = lv.power;
    if (typeof lv.vib === 'number') a.vib = lv.vib;
  } else {
    a.shadow = undefined;
  }
  a.util += ((running ? 1 : 0) - a.util) * ema(dt, 300);
  a.avail += ((on ? 1 : 0) - a.avail) * ema(dt, 600);

  const up = a.machine?.upkeep;
  if (running) {
    const over = Math.max(0, a.temp - s.warn) / 10;
    // health falls from 100 % to the 45 % that calls for maintenance over `pm` running hours
    const wear = up ? 0.55 / (up.pm * 3600) : 5e-5;
    a.health = Math.max(0.05, a.health - dt * wear * a.speed * a.speed * (1 + over));
  }

  if (on && a.temp > s.warn) sim.raise(a, 'temp', 2, `温度高 ${a.temp.toFixed(0)}°C，报警值 ${s.warn}°C`);
  else if (a.temp < s.warn - 2) sim.clear(a, 'temp');
  if (!a.fault && a.temp > s.trip && !cools(s)) host.trip(a, `温度超限 ${a.temp.toFixed(0)}°C，自动停机`);

  if (a.health < 0.35) sim.raise(a, 'health', 3, `健康度 ${(a.health * 100).toFixed(0)}%，建议安排维护`);
  else if (a.health > 0.4) sim.clear(a, 'health');

  if (running && !a.fault && !lv) {
    const rate = (1 / ((a.calib?.mtbf ?? up?.mtbf ?? 3.33) * 3600)) * (1 + (1 - a.health) * 6) * a.speed * a.speed;
    if (Math.random() < rate * dt) host.trip(a, pick(s.faults));
    else if (up?.stops && Math.random() < (up.stops.perHour / 3600) * dt * (host.isNight() ? sim.layout.calendar?.night?.stops ?? 1 : 1)) {
      // a short stop: the operator clears it, no crew needed
      host.trip(a, `短停：${pick(up.stops.reasons)}`);
      a.repairAt = sim.elapsed + rand(up.stops.secs[0], up.stops.secs[1]);
    }
  }
}

/**
 * Applies one field reported by real equipment. Continuous values (temp, power, vib) replace
 * the simulated ones while fresh; state changes go through the same paths operators use.
 */
export function ingestField(sim: PlantSim, id: string, field: string, value: number | string | boolean, src: string, host: TelemetryHost): boolean {
  const a = sim.assets.get(id);
  if (!a) return false;
  // a person's reading (a form filled in on a phone): a measured unit for the quality chart and
  // nothing more; the machine is not reporting on its own, so the simulation keeps running it
  if (src === 'manual') {
    const v = typeof value === 'number' ? value : Number(value);
    if (field === 'measure' && a.measure && Number.isFinite(v)) host.record(a, v, false, true);
    return true;
  }
  a.live ??= { src, at: 0, f: {} };
  const prev = a.live.f[field];
  a.live.src = src;
  a.live.at = Date.now();
  a.live.f[field] = value;
  const num = typeof value === 'number' ? value : Number(value);
  // inventory counts from a stock / booking system: inv.<key> available, cap.<key> capacity
  if (field.startsWith('inv.') || field.startsWith('cap.')) {
    const it = host.inv(field.slice(4));
    if (it && Number.isFinite(num)) {
      if (field.startsWith('inv.')) it.avail = Math.max(0, Math.round(num));
      else it.cap = Math.max(0, Math.round(num));
    }
    return true;
  }
  // vehicles report position and task; their state words are not machine states
  if (a.type === 'agv' || a.type === 'truck') {
    if (field === 'battery' && Number.isFinite(num)) a.battery = num;
    if (field === 'task' && typeof value === 'string') a.task = value;
    return true;
  }
  switch (field) {
    case 'running':
      if (truthy(value)) a.enabled = true;
      else if (falsy(value)) a.enabled = false;
      break;
    case 'state':
      deviceState(sim, a, String(value), src, host);
      break;
    case 'fault':
      if (falsy(value)) deviceRecovered(sim, a, src);
      else deviceFault(sim, a, typeof value === 'string' ? value : '', host);
      break;
    case 'faultCode':
      if (num === 0) deviceRecovered(sim, a, src);
      else if (Number.isFinite(num)) deviceFault(sim, a, a.spec?.faults?.[num - 1] ?? `故障代码 ${num}`, host);
      break;
    case 'health':
      if (Number.isFinite(num)) a.health = clamp(num, 0, 1);
      break;
    case 'toolUsed':
      if (a.tool && Number.isFinite(num)) a.tool.used = Math.max(0, Math.round(num));
      break;
    case 'toolLife':
      if (a.tool && num > 0) a.tool.life = Math.round(num);
      break;
    case 'speed':
      if (Number.isFinite(num)) a.speed = clamp(num > 5 ? num / 100 : num, 0.5, 1.5);
      break;
    case 'measure':
      // one message per measured unit (MQTT)
      if (a.measure && Number.isFinite(num)) host.record(a, num, false, true);
      break;
    case 'mcount': {
      // polled protocols: a new unit was measured when the counter moved
      const last = a.live.f.lastMeasure;
      if (a.measure && prev !== undefined && Number(prev) !== num && typeof last === 'number') host.record(a, last, false, true);
      break;
    }
    case 'stock':
      if (Number.isFinite(num)) a.stock = num;
      break;
    case 'count':
      if (Number.isFinite(num)) a.count = num;
      break;
    case 'cycles':
      // a machine's own part counter: kept for calibration, the twin counts its own units
      break;
    case 'battery':
      if (Number.isFinite(num)) a.battery = num;
      break;
  }
  return true;
}

/** running / idle / blocked / stopped / fault / maint as the machine reports it. */
function deviceState(sim: PlantSim, a: Asset, v: string, src: string, host: TelemetryHost) {
  if (v === 'fault') {
    const f = a.live?.f;
    const code = Number(f?.faultCode);
    deviceFault(sim, a, typeof f?.fault === 'string' && f.fault ? f.fault : code > 0 ? a.spec?.faults?.[code - 1] ?? '' : '', host);
    return;
  }
  deviceRecovered(sim, a, src);
  if (v === 'changeover') {
    // the machine is changing its tool; keep the twin in changeover while it says so
    a.changing = Math.max(a.changing, 5);
    return;
  }
  if (v === 'maint') a.maint = Math.max(a.maint, 5);
  else a.maint = 0;
  if (v === 'stopped') a.enabled = false;
  else if (v !== 'maint') a.enabled = true;
}

function deviceFault(sim: PlantSim, a: Asset, text: string, host: TelemetryHost) {
  const t = text || `设备上报故障（${a.live?.src ?? '设备'}）`;
  if (!a.fault) host.trip(a, t);
  else if (text && a.fault.text !== text) a.fault.text = text;
}

function deviceRecovered(sim: PlantSim, a: Asset, src: string) {
  if (!a.fault) return;
  a.fault = null;
  a.repairAt = undefined;
  sim.clear(a, 'fault');
  sim.note(a, `设备已恢复运行（${src}）`, 'op');
}
