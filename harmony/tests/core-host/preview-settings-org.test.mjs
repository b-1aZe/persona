import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { test } from 'node:test';
import { hostPreviewRtc, hostSettingsMeta, hostOrganizationState } from '../agent-view-core.mjs';
import { startCore } from './host.mjs';
import * as hooks from '../../entry/src/main/ets/core/CoreProjections.ts';

const addon = process.env.PERSONA_SNAPSHOT_NAPI ? createRequire(import.meta.url)(process.env.PERSONA_SNAPSHOT_NAPI) : null;
const read = path => JSON.parse(readFileSync(new URL(`../../../${path}`, import.meta.url), 'utf8'));
const manifest = read('native/app-core/tests/preview_settings_org_manifest.json');
const signals = read('spec/fixtures/preview-rtc/signaling.json');
const timelines = read('spec/fixtures/preview-rtc/fsm-cases.json');
const events = read('spec/fixtures/preview-rtc/datachannel.json');
const rolling = read('spec/fixtures/preview-rtc/rolling-upgrade.json');
const machines = read('spec/fixtures/preview-rtc/machine-projection.json');
const settings = read('spec/fixtures/settings-meta/cases.json');
const states = read('spec/fixtures/organization-snapshot/state-mapping.json');
const tags = ['mouse', 'wheel', 'key', 'text', 'cmd', 'nav', 'reload', 'back', 'forward', 'select_choose',
  'select_close', 'dialog', 'resize', 'degrade', 'heartbeat'];
assert.deepEqual(Object.keys(manifest).sort(), ['organization_state', 'preview_rtc', 'settings_meta']);
assert.deepEqual(Object.keys(manifest.preview_rtc).sort(), ['datachannel', 'fsm', 'machine_projection', 'rolling_upgrade', 'signaling']);

function cases(doc, key, count) {
  assert.equal(key === 'settings_meta' ? doc.schema : doc.version, 1);
  const names = doc.cases.map(row => row.name);
  assert.equal(names.length, count);
  assert.equal(new Set(names).size, count);
  assert.deepEqual(names, manifest[key] ?? manifest.preview_rtc[key]);
  return doc.cases;
}

function validate(result, { valid, error, name }) {
  if (valid) assert.deepEqual(result, { valid }, name);
  else {
    assert.deepEqual(Object.keys(result).sort(), ['error', 'valid']);
    assert.equal(result.valid, false, name);
    assert.ok(error && result.error.includes(error), name);
  }
}

async function preview(call) {
  for (const row of cases(signals, 'signaling', 16)) {
    validate(await call({ operation: 'signaling', input: row.payload }), row);
  }
  for (const { capable, timeout_ms, steps, initial } of cases(timelines, 'fsm', 5)) {
    const events = steps.map(({ op, at_ms, epoch, generation, degrade_reason }) => ({ op, at_ms, epoch, generation, degrade_reason }));
    const actual = await call({ operation: 'fsm', input: { capable, timeout_ms, steps: events } });
    let from = initial.state, epoch = 0, generation = 0;
    const expected = steps.map(step => {
      const { state, accepted = true, changed = state !== from, reason = '' } = step;
      if (accepted && step.epoch !== undefined) ({ epoch, generation } = step);
      const out = { state, accepted, changed, reason, from, epoch, generation };
      from = state;
      return out;
    });
    assert.deepEqual(actual, { initial, steps: expected });
  }
  assert.equal(events.max_message_bytes, 65536);
  for (const row of cases(events, 'datachannel', 29)) {
    const { payload, channel } = row;
    const input = { channel, payload };
    const actual = await call({ operation: 'datachannel', input });
    validate(actual, row);
    const encoded = await call({ operation: 'encode', input });
    if (!row.valid) {
      assert.deepEqual(encoded, actual);
      continue;
    }
    const body = Buffer.from(JSON.stringify(payload));
    const header = Buffer.alloc(6);
    header[0] = 1;
    header[1] = tags.indexOf(payload.t) + 1;
    header.writeUInt32BE(body.length, 2);
    assert.deepEqual(encoded, { channel, frame_hex: Buffer.concat([header, body]).toString('hex') });
    assert.deepEqual(await call({ operation: 'decode', input: encoded }), { payload });
  }
  for (const row of cases(rolling, 'rolling_upgrade', 4)) {
    const { name, signal_route, node_capabilities, hub_supports_rtc, signal, ...want } = row;
    const input = { signal_route, node_capabilities, hub_supports_rtc, signal };
    assert.deepEqual(await call({ operation: 'rolling_upgrade', input }), want, name);
  }
  for (const row of cases(machines, 'machine_projection', 3)) {
    const { node_protocol, node_capabilities, module_features, preview_webrtc, wire } = row;
    const input = { node_protocol, node_capabilities, module_features, required_feature: 'module.screen-share' };
    assert.deepEqual(await call({ operation: 'machine_projection', input }), { preview_webrtc, wire });
  }
}

async function metadata(call) {
  const { schema, fingerprint: { keys: entries, hash }, legacy_setting } = settings;
  assert.equal(await call({ operation: 'fingerprint', input: { schema, keys: entries } }), hash);
  assert.deepEqual(await call({ operation: 'legacy_setting', input: legacy_setting }), legacy_setting);
  for (const row of cases(settings, 'settings_meta', 8)) {
    const { drop = [], report = [], reverse, disabled, legacy, expected } = row;
    const keys = entries.filter(e => !drop.includes(e.key) && !report.some(r => r.key === e.key)).concat(report);
    if (reverse) keys.reverse();
    const input = { enabled: !disabled, catalog: { schema, entries }, client: legacy ? null : { schema, keys } };
    assert.deepEqual(await call({ operation: 'compare', input }), expected ? { ...expected, catalog_hash: hash } : null);
  }
}

async function runtime(call) {
  for (const { input, expected } of cases(states, 'organization_state', 14)) assert.deepEqual(await call(input), expected);
}

const suites = [
  ['preview_rtc', 'coreProjectPreviewRtc', hostPreviewRtc, hooks.projectPreviewRtcOrFallback, preview,
    { operation: 'signaling', input: signals.cases[0].payload }],
  ['settings_meta', 'coreProjectSettingsMeta', hostSettingsMeta, hooks.projectSettingsMetaOrFallback, metadata,
    { operation: 'fingerprint', input: { schema: 1, keys: [] } }],
  ['organization_state', 'coreProjectOrganizationState', hostOrganizationState, hooks.projectOrganizationStateOrFallback,
    runtime, states.cases[0].input],
];

for (const [kind, symbol, host, project, run, example] of suites) {
  test(`${kind}: complete ordered replay using host_replay and the ${addon ? 'Node-API' : 'helper'} hook`, async t => {
    const core = startCore();
    t.after(() => core.kill());
    t.after(hooks.resetCoreProjections);
    const native = addon ? addon[symbol] : host;
    assert.equal(typeof native, 'function');
    hooks.registerCoreProjections({ [symbol]: native });
    hooks.registerCoreProjections({ coreProjectSort: () => '[]' });
    assert.equal(hooks.getCoreProjections()[symbol], native);
    await run(async request => {
      const value = await core.projection(kind, request);
      const hooked = project(JSON.stringify(request), JSON.parse, () => assert.fail('unexpected fallback'));
      assert.deepEqual(hooked, value);
      return value;
    });
    const raw = JSON.stringify(example);
    const atLimit = raw.replace('{', '{' + ' '.repeat(512 * 1024 - Buffer.byteLength(raw)));
    assert.deepEqual(JSON.parse(native(atLimit)), await core.projection(kind, example));
    const key = Object.keys(example)[0];
    const duplicate = `{"${key}":${JSON.stringify(example[key])},${raw.slice(1)}`;
    for (const bad of ['{', '[]', '{}', 'null', duplicate, raw + '{}', atLimit.replace('{', '{ ')]) {
      assert.throws(() => native(bad));
      assert.equal(project(bad, JSON.parse, () => 'fallback'), 'fallback');
    }
    await core.end();
  });

  test(`${kind}: absent, throwing, rejected and reset hooks fall back once without affecting siblings`, t => {
    t.after(hooks.resetCoreProjections);
    const [, sibling, , other] = suites.find(([name]) => name !== kind);
    const partial = { [sibling]: () => 'false' };
    Object.defineProperty(partial, symbol, { get() { throw new Error('not installed'); } });
    hooks.registerCoreProjections(partial);
    assert.equal(hooks.hasCoreProjection(symbol), false);
    for (const failure of [undefined, () => '', () => '{', () => '{}', () => { throw new Error('unavailable'); }]) {
      if (failure) hooks.registerCoreProjections({ [symbol]: failure });
      let count = 0;
      assert.equal(project('{}', raw => JSON.parse(raw).value, () => ++count), 1);
      assert.equal(other('{}', JSON.parse, () => assert.fail('lost sibling')), false);
    }
    hooks.resetCoreProjections();
    assert.equal(hooks.hasCoreProjection(symbol), false);
    assert.equal(hooks.hasCoreProjection(sibling), false);
  });
}
