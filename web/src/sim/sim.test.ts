import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import vm from 'node:vm';
import { PlantState, ServerMessage } from '../protocol/sfp.ts';
import { neededSimReady, SR_USED_NAMES } from '../three/simready.ts';
import type { PlantLayout } from '../core/layout.ts';

const ENGINE_BUNDLE = path.resolve(import.meta.dirname, '../../../server/internal/engine/js/engine.js');

interface SFBridge {
  init(): string;
  list(): string;
  step(dt: number): void;
  advance(company: string, seconds: number, stepSec?: number): void;
  setClock(clockSec: number): void;
  frame(company: string, plant?: string): string;
  snapshot(company: string): string;
  command(company: string, plant: string, asset: string, cmd: string, arg?: number): string;
  save(company: string): string;
  restore(company: string, data: string): string;
}

/** Deterministic PRNG (Mulberry32) so two runs from the same seed agree bit-for-bit. */
function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function loadEngine(seed = 42): SFBridge {
  const src = readFileSync(ENGINE_BUNDLE, 'utf8');
  const rng = mulberry32(seed);
  const fixedNow = Date.UTC(2026, 9, 15, 8, 0, 0);
  const FakeDate = class extends Date {
    constructor(...args: unknown[]) {
      if (args.length === 0) super(fixedNow);
      else super(...(args as [number]));
    }
    static override now() {
      return fixedNow;
    }
  };
  const FakeMath = Object.create(Math, {
    random: { value: rng, enumerable: false, configurable: true, writable: true },
  });
  const ctx = vm.createContext({
    Math: FakeMath,
    Date: FakeDate,
    console: { log() {}, info() {}, warn() {}, error() {} },
    host: { log() {} },
  });
  vm.runInContext(src, ctx, { filename: 'engine.js' });
  const sf = ctx.SF as SFBridge;
  sf.init();
  return sf;
}

describe('simulation engine (seeded)', { skip: !existsSync(ENGINE_BUNDLE) && 'run npm run build:engine first' }, () => {
  it('runs deterministically from the same seed and fixed clock', () => {
    const a = loadEngine(20261211);
    const b = loadEngine(20261211);
    a.setClock(8 * 3600);
    b.setClock(8 * 3600);
    a.advance('huaduan', 300, 1);
    b.advance('huaduan', 300, 1);
    assert.equal(a.snapshot('huaduan'), b.snapshot('huaduan'));
  });

  it('produces PlantState frames conforming to SFP/1 Zod schema', () => {
    const sf = loadEngine(101);
    sf.step(0.5);
    const companies = JSON.parse(sf.list()) as { id: string; plants: { id: string }[] }[];
    assert.ok(companies.length > 0, 'expected at least one built-in company');

    for (const c of companies) {
      const raw = JSON.parse(sf.frame(c.id, 'all')) as {
        company: string;
        timeScale: number;
        plants: Record<string, unknown>;
      };
      const wrapped = ServerMessage.safeParse({ type: 'frame', data: raw });
      assert.ok(wrapped.success, `company ${c.id} frame failed SFP schema: ${wrapped.error?.message}`);
      for (const [pid, state] of Object.entries(raw.plants)) {
        const parsed = PlantState.safeParse(state);
        assert.ok(parsed.success, `${c.id}/${pid} failed PlantState schema: ${parsed.error?.message}`);
      }
    }
  });

  it('handles machine commands and rejects invalid targets', () => {
    const sf = loadEngine(7);
    const snap = JSON.parse(sf.snapshot('huaduan')) as {
      plants: { id: string; assets: { id: string; type: string; state: string }[] }[];
    };
    const plant = snap.plants[0];
    const machine = plant.assets.find((a) => !['conveyor', 'buffer', 'outfeed', 'warehouse', 'fgzone', 'agv', 'truck', 'table'].includes(a.type));
    assert.ok(machine, 'expected at least one machine asset');

    const stopRes = JSON.parse(sf.command('huaduan', plant.id, machine.id, 'stop')) as { ok: boolean };
    assert.equal(stopRes.ok, true);
    sf.step(0.5);

    const afterStop = JSON.parse(sf.snapshot('huaduan')) as typeof snap;
    const stopped = afterStop.plants[0].assets.find((a) => a.id === machine.id);
    assert.equal(stopped?.state, 'stopped');

    const startRes = JSON.parse(sf.command('huaduan', plant.id, machine.id, 'start')) as { ok: boolean };
    assert.equal(startRes.ok, true);

    const badAsset = JSON.parse(sf.command('huaduan', plant.id, 'NO-SUCH-MACHINE', 'stop')) as { ok: boolean };
    assert.equal(badAsset.ok, false);
  });

  it('preserves state across save() and restore() round-trip', () => {
    const sf = loadEngine(99);
    sf.advance('huaduan', 120, 1);
    const saved = sf.save('huaduan');
    assert.ok(saved.length > 100);

    const fresh = loadEngine(99);
    const res = JSON.parse(fresh.restore('huaduan', saved)) as { restored: string[]; skipped: string[] };
    assert.ok(res.restored.length > 0, 'expected restored plants');
    assert.deepEqual(res.skipped, []);

    const beforeFrame = JSON.parse(sf.frame('huaduan', 'all')) as { plants: Record<string, { elapsed: number }> };
    const afterFrame = JSON.parse(fresh.frame('huaduan', 'all')) as { plants: Record<string, { elapsed: number }> };
    for (const pid of Object.keys(beforeFrame.plants)) {
      assert.equal(afterFrame.plants[pid].elapsed, beforeFrame.plants[pid].elapsed);
    }
  });
});

describe('SimReady lazy asset selection', () => {
  const baseLayout = (overrides: Partial<PlantLayout>): PlantLayout => ({
    site: 'hall',
    flow: 'belt',
    logistics: {
      internal: 'agv',
      store: 'racks',
      inbound: { vehicle: 'truck' },
      outbound: { vehicle: 'truck', count: 1 },
    },
    lines: [],
    ...overrides,
  } as PlantLayout);

  it('never requests unused SimReady models (booth, packtable, compressor, etc.)', () => {
    const used = new Set(SR_USED_NAMES);
    for (const unused of ['booth', 'packtable', 'bench', 'tools', 'compressor', 'ibc', 'drum', 'crate'] as const) {
      assert.equal(used.has(unused), false, `${unused} should not be in SR_USED_NAMES`);
    }
  });

  it('requests minimal subset for outdoor walk-flow site without racks or AGVs', () => {
    const need = neededSimReady([
      baseLayout({
        site: 'outdoor',
        flow: 'walk',
        logistics: {
          internal: 'none',
          store: 'none',
          inbound: { vehicle: 'none' },
          outbound: { vehicle: 'rider', count: 1 },
        },
        lines: [],
      }),
    ]);
    assert.deepEqual(need, []);
  });

  it('includes forklift, robot arm, press rail, and hot machine dressing only when present', () => {
    const need = new Set(
      neededSimReady([
        baseLayout({
          site: 'hall',
          flow: 'belt',
          logistics: {
            internal: 'forklift',
            store: 'racks',
            inbound: { vehicle: 'truck' },
            outbound: { vehicle: 'truck', count: 1 },
          },
          lines: [
            {
              stations: [
                { machine: { look: { archetype: 'robot' }, thermal: { run: 20 } } },
                { machine: { look: { archetype: 'press' }, thermal: { run: 120 } } },
              ],
            } as unknown as PlantLayout['lines'][number],
          ],
        }),
      ]),
    );
    for (const expected of ['column', 'extinguisher', 'roller', 'guard', 'rack', 'loaded', 'forklift', 'arm', 'bins', 'rail', 'fan', 'firestand'] as const) {
      assert.equal(need.has(expected), true, `missing expected model ${expected}`);
    }
    assert.equal(need.has('amr'), false, 'forklift plant should not fetch amr');
  });
});
