// Opt-in deterministic cross-language checks, independent of the host fixture replay.
// Only test overlays see unexported Go readers. No build, live service or network in the Rust projections.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import * as web from '../../../web/src/lib/preview-rtc.ts';
import { startCore } from '../../../harmony/tests/core-host/host.mjs';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const read = path => JSON.parse(readFileSync(path, 'utf8'));
const fixture = name => read(join(root, 'spec/fixtures', name + '.json'));
const signals = fixture('preview-rtc/signaling').cases.map(c => c.payload);
const events = fixture('preview-rtc/datachannel').cases.map(({ channel, payload }) => ({ channel, payload }));
const settings = fixture('settings-meta/cases');
const states = fixture('organization-snapshot/state-mapping').cases.map(c => c.input);
const required_feature = 'module.screen-share';
let seed = 38;
function choose(xs) {
  seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
  return xs[Math.floor(seed / 2 ** 32 * xs.length)];
}

function goReference(dir, rtc, manager) {
  const overlay = join(dir, 'overlay.json');
  const packages = ['internal/modules/screen-share/nodescreen', 'internal/assistant'];
  writeFileSync(join(dir, 'rtc-in.json'), JSON.stringify(rtc));
  writeFileSync(join(dir, 'manager-in.json'), JSON.stringify(manager));
  writeFileSync(overlay, JSON.stringify({ Replace: {
    [join(root, 'server', packages[0], 'native_preview_test.go')]: join(import.meta.dirname, 'preview_rtc_go_test.go'),
    [join(root, 'server', packages[1], 'native_manager_test.go')]: join(import.meta.dirname, 'settings_org_go_test.go'),
  } }));
  execFileSync('python3', ['scripts/heavy_slot.py', 'run', '--kind', 'go', '--', 'go', '-C', 'server', 'test',
    '-count=1', '-overlay', overlay, '-run', '^TestNative(Preview|Manager)Reference$', ...packages.map(p => `./${p}`)], {
    cwd: root, env: { ...process.env, GOPROXY: 'off', PERSONA_NATIVE_REPLAY_DIR: dir }, timeout: 600000, stdio: ['ignore', 2, 2],
  });
  const preview = read(join(dir, 'rtc-out.json'));
  for (const [key, inputs] of Object.entries(rtc)) assert.equal(preview[key].length, inputs.length, key);
  return { ...preview, ...read(join(dir, 'manager-out.json')) };
}

function signalCorpus() {
  const rows = [...signals, ...['\u0000', '\u0007', '\u000b', '\u007f', '\u00a0', '\u200b', 'q"\\', 'e\u0301'].map(kind => ({ ...signals[0], kind }))];
  const [offer, answer, ice, fallback] = signals;
  for (const [key, limit] of [['session', 128], ['tab', 128], ['sdp', 32768]]) {
    for (const n of [0, 1, limit - 1, limit, limit + 1]) rows.push({ ...offer, [key]: 'a'.repeat(n) });
  }
  for (const [key, limit] of [['candidate', 2048], ['sdp_mid', 64], ['username_fragment', 256]]) {
    for (const n of [0, 1, limit - 1, limit, limit + 1]) rows.push({ ...ice, candidate: { ...ice.candidate, [key]: 'a'.repeat(n) } });
  }
  for (const n of [-1, 0, 255, 256, 65535, 65536]) rows.push({ ...ice, candidate: { candidate: 'ice', sdp_mline_index: n } });
  for (const reason of [...web.RTC_DEGRADE_REASONS, 'hub_legacy', 'future', '']) {
    for (const n of [0, 511, 512, 513]) rows.push({ ...fallback, degrade: { reason, detail: 'x'.repeat(n) } });
  }
  const values = [undefined, '', 'a:b.', 'bad/tab', 'bad\n', 'é', 0, 1, 2, -1, 1.5, Number.MAX_SAFE_INTEGER,
    false, [], {}, null, { candidate: 'ice\u007f' }, { candidate: 'ok' }, { reason: 'ice_timeout' }];
  for (let i = 0; i < 3000; i++) {
    const field = choose(['version', 'kind', 'session', 'tab', 'epoch', 'generation', 'sdp', 'candidate', 'degrade', 'extension']);
    rows.push({ ...choose([offer, answer, ice, fallback]), [field]: choose(values) });
  }
  return rows;
}

function timelineCorpus() {
  const rows = fixture('preview-rtc/fsm-cases').cases.map(({ capable, timeout_ms, steps }) => ({ capable, timeout_ms,
    steps: steps.map(({ op, at_ms, epoch, generation, degrade_reason }) => ({ op, at_ms, epoch, generation, degrade_reason })) }));
  for (let i = 0; i < 768; i++) {
    const timeout_ms = choose([-1, 0, 1, 100, 4000, 10000]);
    const deadline = timeout_ms > 0 ? timeout_ms : web.RTC_CONNECT_TIMEOUT_MS;
    const steps = [{ op: choose(['offer', 'answer', 'candidate']), at_ms: 0, epoch: 2, generation: 3 }];
    for (let j = 0; j < 15; j++) {
      const op = choose(['offer', 'answer', 'candidate', 'connected', 'degrade', 'tick', j < 6 ? 'tick' : 'close']);
      const at_ms = choose([-1, 0, 1, deadline - 1, deadline, deadline + 1]);
      steps.push({ op, at_ms, epoch: choose([0, 1, 2, 3, 9]), generation: choose([0, 1, 2, 3, 4, 5, 9]),
        degrade_reason: choose(['unknown', '', 'error', 'unsupported', 'ice_timeout', 'capability_absent']) });
    }
    rows.push({ capable: i % 5 !== 0, timeout_ms, steps });
  }
  return rows;
}

function eventCorpus() {
  const rows = [...events];
  const add = (payload, channel = 'control') => rows.push({ payload, channel });
  for (const [payload, key, limit] of [
    [{ t: 'mouse', type: 'move' }, 'buttons', 31], [{ t: 'mouse', type: 'down' }, 'clicks', 10],
    [{ t: 'mouse', type: 'up' }, 'mods', 15], [{ t: 'wheel' }, 'dx', 1e6], [{ t: 'wheel' }, 'dy', 1e6],
    [{ t: 'key', type: 'up', code: 'a' }, 'key_code', 65535], [{ t: 'key', type: 'down', key: 'b' }, 'location', 7],
    [{ t: 'select_choose', id: 1 }, 'index', 1e6], [{ t: 'select_close' }, 'id', 0xffffffff],
    [{ t: 'resize', h: 1 }, 'w', 16384], [{ t: 'resize', w: 1 }, 'h', 16384], [{ t: 'resize', w: 1, h: 1 }, 'dpr', 8],
  ]) {
    for (const value of [-limit - 1, -limit, -1, 0, 1, limit - 1, limit, limit + 1, limit + 0.5]) add({ ...payload, [key]: value });
  }
  for (const [payload, key, max] of [[{ t: 'text' }, 'text', 16384], [{ t: 'key', type: 'down' }, 'key', 64],
    [{ t: 'dialog' }, 'text', 16384], [{ t: 'nav' }, 'url', 4096], [{ t: 'degrade', reason: 'error' }, 'detail', 512]]) {
    for (const n of [max - 1, max, max + 1]) add({ ...payload, [key]: 'é'.repeat(Math.floor(n / 2)) + 'a'.repeat(n % 2) });
  }
  for (const n of [65529, 65530, 65531, 65535, 65536, 65537]) {
    const value = { t: 'heartbeat', pad: '' };
    value.pad = 'x'.repeat(n - Buffer.byteLength(JSON.stringify(value)));
    add(value);
  }
  add({ t: 'text', text: 'x'.repeat(65537) });
  const keys = ['t', 'type', 'button', 'buttons', 'mods', 'clicks', 'key', 'key_code', 'code', 'x', 'y', 'dx', 'dy', 'text', 'url',
    'repeat', 'name', 'reason', 'index', 'id', 'w', 'h', 'location', 'dpr', 'seq', 'mobile', 'full', 'on', 'accept', 'select', 'png', 'future'];
  const values = [-1, -1.5, 0, 0.5, 1, 8, 31, 32, 65536, 2 ** 32, 2 ** 32 - 1, '', 'none', 'move', 'new', 'left', 'undo', 'é',
    true, false, undefined, null, { future: true }, ['unknown']];
  for (let i = 0; i < 4096; i++) {
    const { payload } = choose(events.slice(0, 17));
    add({ ...payload, [choose(keys)]: choose(values) }, choose(['input', 'input', 'control', 'control', 'future']));
  }
  return rows;
}

function verdict(fn) {
  try { fn(); return { valid: true }; } catch (error) { return { valid: false, error: error.message }; }
}

function frameCorpus() {
  const frames = [];
  const add = (frame, channel = 'input') => frames.push({ channel, frame_hex: Buffer.from(frame).toString('hex') });
  for (const { channel, payload } of events.slice(0, 17)) {
    const frame = web.encodeRTCDataChannelEvent(payload);
    add(frame, channel);
    for (let i = 0; i < 6; ++i) {
      for (const byte of [0, 1, 2, 15, 16, 255]) {
        const copy = frame.slice();
        copy[i] = byte;
        add(copy, channel);
      }
    }
    for (const n of [0, 1, 5, 6, 7, frame.length - 1]) add(frame.slice(0, n), channel);
    add([...frame, 0]);
  }
  for (const byte of [0xff, 0x20]) add([1, 7, 0, 0, 0, 1, byte]);
  for (const n of [65535, 65536, 65537]) {
    const frame = Buffer.alloc(n, 32);
    frame[0] = 1;
    frame[1] = 7;
    frame.writeUInt32BE(n - 6, 2);
    frame.write('{"t":"reload"}', 6);
    add(frame);
  }
  return frames;
}

function runtimeCorpus() {
  const rows = [...states,
    { machine_status: 'available', session_status: 'future_status' },
    { machine_status: 'available', session_state: '', session_status: 'future_status' },
    { machine_status: 'available', session_state: 'future', session_status: 'future_status' },
  ];
  for (const machine_status of ['available', 'offline', 'unknown', 'stale', 'not_applicable']) {
    for (const subagent_running of [undefined, true, false]) rows.push({ machine_status, subagent_running, no_session: true });
    for (const session_state of ['needs_you', 'working', 'idle', 'offline', 'unread', 'unknown', 'future', '']) {
      for (const session_status of ['idle', 'working', 'offline', 'blocked', 'interrupted', 'done', 'unknown', 'future_status', '']) {
        for (let i = 0; i < 32; ++i) {
          rows.push({ machine_status, session_state, session_status, background_waiting: !!(i & 1), awaits_reply: !!(i & 2),
            owner_decision: !!(i & 4), supervisor_wait: !!(i & 8), accept_loaded: !!(i & 16),
            turn_error: choose(['', '', '', 'error']), start_failed: choose([true, false, false, false, false]),
            planned: choose([true, false, false, false, false]), pending_interactions: choose([0, 0, 1]) });
        }
      }
    }
  }
  return rows;
}

function webTrace(input) {
  const machine = new web.RTCMachine({ capable: input.capable, timeoutMs: input.timeout_ms });
  const initial = { state: machine.stateOf(), reason: machine.reasonOf() };
  const steps = input.steps.map(({ op, at_ms, epoch, generation, degrade_reason }) => {
    const { to, ...step } = machine[op](at_ms, epoch, generation, degrade_reason);
    return { ...step, state: to };
  });
  return { initial, steps };
}

async function compareRtc(t, core, corpus, go) {
  const run = (operation, input) => core.projection('preview_rtc', { operation, input });
  for (const [i, input] of corpus.signals.entries()) {
    const expected = go.signals[i];
    const browser = verdict(() => web.parseRTCSignal(JSON.stringify(input)));
    // Web interpolates the original invalid kind; Go %q escapes it. Check each
    // exact diagnostic against the input rather than discarding the quoted value.
    if (typeof input.kind === 'string' && !web.isRTCSignalKind(input.kind)) {
      assert.deepEqual(browser, { valid: false, error: `unknown signaling kind "${input.kind}"` });
      assert.equal(expected.valid, false);
      assert.ok(expected.error.startsWith('unknown signaling kind '));
    } else assert.deepEqual(browser, expected, `Web signal ${i}`);
    assert.deepEqual(await run('signaling', input), expected, `signal ${i}`);
  }
  let steps = 0;
  for (const [i, input] of corpus.timelines.entries()) {
    assert.deepEqual(webTrace(input), go.timelines[i], `Web trace ${i}`);
    assert.deepEqual(await run('fsm', input), go.timelines[i], `trace ${i}`);
    steps += input.steps.length;
  }
  let encoded = 0;
  for (const [i, input] of corpus.events.entries()) {
    const { channel, payload } = input;
    const { frame_hex, event, ...expected } = go.events[i];
    const text = JSON.stringify(payload);
    assert.deepEqual(verdict(() => web.decodeRTCDataChannelMessage(channel, true, text)), expected, `Web event ${i}`);
    assert.deepEqual(await run('datachannel', input), expected, `event ${i}`);
    if (expected.valid) {
      // Go omits zeros and extensions. Compare the decoded event from its actual binary encoder.
      assert.deepEqual(await run('decode', { channel, frame_hex }), { payload: event }, `Go frame ${i}`);
      assert.deepEqual(web.decodeRTCDataChannelMessage(channel, false, Buffer.from(frame_hex, 'hex')), event);
    }
    const rustFrame = await run('encode', input);
    if (channel !== 'input' && channel !== 'control') {
      assert.deepEqual(rustFrame, expected, `channel ${i}`);
      continue;
    }
    // The text and frame limits differ by the header. Call the Web encoder even for rejected text.
    let webFrame;
    const verdictWeb = verdict(() => { webFrame = web.encodeRTCDataChannelEvent(payload); });
    if (webFrame) {
      assert.deepEqual(rustFrame, { channel, frame_hex: Buffer.from(webFrame).toString('hex') }, `encoded ${i}`);
      assert.deepEqual(await run('decode', rustFrame), { payload: web.decodeRTCDataChannelMessage(channel, false, webFrame) });
      encoded++;
    } else assert.deepEqual(rustFrame, verdictWeb, `size ${i}`);
  }
  for (const [i, frame] of corpus.frames.entries()) {
    let payload;
    const bytes = Buffer.from(frame.frame_hex, 'hex');
    const browser = verdict(() => { payload = web.decodeRTCDataChannelMessage(frame.channel, false, bytes); });
    const expected = go.frames[i];
    // The node passes binary payloads to its JSON decoder. Web first checks UTF-8 and blank text.
    if (bytes.length === 7 && bytes.readUInt32BE(2) === 1 && [0xff, 0x20].includes(bytes[6])) {
      assert.deepEqual(browser, { valid: false, error: bytes[6] === 0xff ? 'data channel message is not valid UTF-8' : 'empty data channel message' });
      assert.deepEqual(expected, { valid: false, error: 'invalid data channel JSON' });
    } else assert.deepEqual(browser, expected, `Web header ${i}`);
    assert.deepEqual(await run('decode', frame), expected.valid ? { payload } : expected, `header ${i}`);
  }
  for (const [i, row] of corpus.routes.entries()) {
    const { hub_supports_rtc, node_capabilities, signal_route, signal } = row;
    const route = web.negotiateRTCRoute({ hubSupportsRTC: hub_supports_rtc, nodeCapabilities: node_capabilities, signalRoute: signal_route }, signal);
    const { http_status, node_calls, legacy_preview_route, ...decision } = await run('rolling_upgrade', row);
    assert.deepEqual(decision, go.routes[i]);
    assert.deepEqual({ ...decision, http_status, node_calls }, { negotiated_transport: route.negotiatedTransport,
      fallback: route.fallback, routed: route.routed, http_status: route.httpStatus, node_calls: route.nodeCalls });
    assert.equal(legacy_preview_route, node_capabilities.includes('preview'));
  }
  for (const [i, input] of corpus.machines.entries()) {
    const projection = await run('machine_projection', { ...input, required_feature });
    assert.deepEqual(projection, go.machines[i]);
    assert.equal(web.nodePreviewWebRTCAdvertised(projection.wire), projection.preview_webrtc);
  }
  t.diagnostic(`Go + Web: ${corpus.signals.length} signals, ${steps} steps in ${corpus.timelines.length} traces, ` +
    `${corpus.events.length} events, ${encoded} Web frame round trips, ${corpus.frames.length} frame probes, ` +
    `${corpus.routes.length} routes and ${corpus.machines.length} machine projections`);
}

async function compareManager(t, core, input, go) {
  assert.equal(go.states.length, input.states.length);
  for (const [i, { no_session, ...facts }] of input.states.entries()) {
    assert.deepEqual(await core.projection('organization_state', facts), go.states[i], `state ${i}: ${JSON.stringify(facts)}`);
  }
  const run = (operation, input) => core.projection('settings_meta', { operation, input });
  assert.deepEqual(await run('legacy_setting', input.legacy), go.legacy);
  assert.equal(go.catalogs.length, 2);
  for (const { schema, entries, catalog_hash } of go.catalogs) {
    assert.equal(await run('fingerprint', { schema, keys: entries.toReversed() }), catalog_hash);
  }
  assert.equal(go.comparisons.length, (input.changes.length + 8 + 512) * 2);
  for (const [i, { catalog, client, enabled, expected, error }] of go.comparisons.entries()) {
    const { schema, entries } = go.catalogs[catalog];
    const promise = run('compare', { catalog: { schema, entries }, client, enabled });
    if (error) {
      assert.equal(expected, null);
      await assert.rejects(promise, e => e.message === `the core refused: ${JSON.stringify(error)}`, `drift ${i}`);
    } else assert.deepEqual(await promise, expected, `drift ${i}`);
  }
  t.diagnostic(`Go: ${go.comparisons.length} drift cases with ${go.catalogs.map(c => c.entries.length).join('/')} real and merged keys, ` +
    `two hashes and legacy wire, ${go.states.length} runtime mappings`);
}

test('native replay vs. real peer, hub, manager and browser readers', { timeout: 900000 }, async t => {
  const dir = mkdtempSync(join(tmpdir(), 'native-readers-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const rtc = { signals: signalCorpus(), timelines: timelineCorpus(), events: eventCorpus(), frames: frameCorpus(), routes: [], machines: [] };
  for (const node_capabilities of [[], ['preview'], ['preview_webrtc_v1'], ['preview', 'preview_webrtc_v1'], ['future', 'preview_webrtc_v2']]) {
    for (const hub_supports_rtc of [true, false]) {
      rtc.routes.push({ hub_supports_rtc, node_capabilities, signal_route: hub_supports_rtc ? 'present' : 'absent', signal: signals[0] });
    }
    for (const node_protocol of [-1, 0, 1, 2]) {
      for (const module_features of [[], ['modules'], [required_feature], ['modules', 'module.other'], ['modules', required_feature]]) {
        rtc.machines.push({ node_capabilities, node_protocol, module_features });
      }
    }
  }
  const manager = { states: runtimeCorpus(), changes: settings.cases.map(({ name, expected, ...row }) => row), legacy: settings.legacy_setting };
  const go = goReference(dir, rtc, manager);
  const core = startCore();
  t.after(() => core.kill());
  await compareRtc(t, core, rtc, go);
  await compareManager(t, core, manager, go);
  await core.end();
});
