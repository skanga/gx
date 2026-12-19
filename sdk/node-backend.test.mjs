import assert from 'node:assert/strict';
import test from 'node:test';
import fs from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { createGxEngine, createGxTerminal, getBackendInfo } from './node.mjs';

test('backend probing respects requested surface and never opens a session', async () => {
  const nativeAddon = { openCore() { throw new Error('session failed'); } };
  const info = await getBackendInfo({ nativeAddon });
  assert.deepEqual(info, { surface: 'agent', backend: 'native', attempts: [{backend:'native', available:true, reason:null}] });
  const terminal = await getBackendInfo({ surface:'terminal', nativeAddon, backend:'native' });
  assert.equal(terminal.backend, 'unavailable');
  assert.equal(terminal.attempts[0].reason.code, 'LIBFX_NATIVE_SURFACE_MISSING');
  await assert.rejects(createGxEngine({ backend:'native', nativeAddon, workspace:'.', stateDir:'.', model:'fixture' }), /session failed/);
  await assert.rejects(getBackendInfo({ model: 'ignored' }), /does not accept model/);
  await assert.rejects(getBackendInfo({ backend:'invalid' }), TypeError);
  const failed = await getBackendInfo({ nativeAddon:false, wasm:new Uint8Array(1) });
  assert.deepEqual(failed.attempts.map(a => a.reason.code), ['LIBFX_NATIVE_DISABLED','LIBFX_WASM_LOAD_FAILED']);
});

const assets = process.env.GX_TEST_WASM_DIR;
test('Go WebAssembly fallback runs a prompt and a terminal', { skip: !assets, timeout: 30000 }, async t => {
  globalThis.fs = fs;
  await import(join(assets, 'wasm_exec.js'));
  const workspace = fs.mkdtempSync(join(tmpdir(), 'gx-wasm-'));
  t.after(() => fs.rmSync(workspace, { recursive:true, force:true }));
  const wasm = join(assets, 'gx-acp.wasm');
  const term = join(assets, 'gx-term.wasm');
  const {checkCodexHost} = await import("./testdata/codex-host.mjs");
  await checkCodexHost({workspace, stateDir:join(workspace,"codex"), backend:"wasm", wasm});
  const {checkCustomHost} = await import('./testdata/custom-host.mjs');
  await checkCustomHost({workspace, stateDir:join(workspace,'custom'), backend:'wasm', wasm});
  const {checkGatewayHost} = await import('./testdata/gateway-host.mjs');
  await checkGatewayHost({workspace, stateDir:join(workspace,'gateway'), backend:'wasm', wasm});
  const {checkGoogleHost} = await import('./testdata/google-host.mjs');
  const {checkGrokHost} = await import('./testdata/grok-host.mjs');
  await checkGoogleHost({workspace, stateDir:join(workspace,'google'), backend:'wasm', wasm});
  await checkGrokHost({workspace, stateDir:join(workspace,'grok'), backend:'wasm', wasm});
  const options = { nativeAddon:false, workspace, stateDir:join(workspace, 'state'), model:'fixture',
    provider:'chat', apiKey:'fixture', baseURL:'https://fixture.invalid/v1' };
  assert.equal((await getBackendInfo({ wasm, surface:'terminal' })).backend, 'unavailable');
  assert.equal((await getBackendInfo({ wasm:term, backend:'wasm' })).backend, 'unavailable');
  const engine = await createGxEngine({ ...options, wasm, fetch: async () => new Response(
    'data: {"choices":[{"delta":{"content":"ready"},"finish_reason":"stop"}]}\n\ndata: [DONE]\n\n',
    {headers:{'content-type':'text/event-stream'}}) });
  try {
    const result = await Array.fromAsync(engine.prompt('hello'));
    assert.match(JSON.stringify(result), /ready/);
  } finally { await engine.close(); }
  const terminal = await createGxTerminal({ ...options, wasm:term, terminal:{
    cols:90, rows:24, write(){}, onData(){}, onResize(){},
  }});
  try {
    await terminal.interactive;
    terminal.write('/exit\r');
    assert.equal(await terminal.exited, 0);
  } finally { terminal.abort(); }
});

// Port of fx's Node Wasm cache and backend probe replacement cases.
test('local Wasm probes share compilation with engines and retry repaired files', { skip: !assets, timeout:30000 }, async t => {
  globalThis.fs = fs;
  await import(join(assets, 'wasm_exec.js'));
  const workspace = fs.mkdtempSync(join(tmpdir(), 'gx-cache-'));
  t.after(() => fs.rmSync(workspace, { recursive:true, force:true }));
  const wasm = join(workspace, 'agent.wasm');
  const url = pathToFileURL(wasm);
  const probe = source => getBackendInfo({ backend:'wasm', wasm:source });
  const compile = t.mock.method(WebAssembly, 'compile');
  const read = t.mock.method(fs.promises, 'readFile');
  assert.equal((await probe(wasm)).attempts[0].reason.causeCode, 'ENOENT');
  fs.writeFileSync(wasm, 'broken');
  assert.equal((await probe(url)).backend, 'unavailable');
  fs.copyFileSync(join(assets, 'gx-acp.wasm'), wasm);
  const results = await Promise.all([probe(wasm), probe(url), probe(url.href)]);
  assert.deepEqual(results.map(r => r.backend), ['wasm','wasm','wasm']);
  assert.equal(read.mock.callCount(), 3);
  assert.equal(compile.mock.callCount(), 2);

  const other = join(workspace, 'other.wasm');
  fs.renameSync(wasm, other);
  assert.equal((await probe(other)).backend, 'wasm');
  assert.equal(compile.mock.callCount(), 3);
  const engine = await createGxEngine({ backend:'wasm', wasm, workspace, stateDir:join(workspace,'state'),
    provider:'chat', model:'fixture', apiKey:'fixture', baseURL:'https://fixture.invalid/v1' });
  await engine.close();
  assert.equal((await probe(url)).backend, 'wasm');
  assert.equal(compile.mock.callCount(), 3);
});

// Port of fx/sdk/tests/test-backend-info.mjs.
test('native probes distinguish missing files, dependencies and incompatible modules', async t => {
  const dir = fs.mkdtempSync(join(tmpdir(), 'gx-addon-'));
  t.after(() => fs.rmSync(dir, { recursive:true, force:true }));
  const missing = join(dir, 'missing.node');
  const broken = join(dir, 'broken.mjs');
  const corrupt = join(dir, 'corrupt.node');
  fs.writeFileSync(broken, "import './missing-dependency.mjs';");
  fs.writeFileSync(corrupt, 'invalid addon');
  for (const [nativeAddon, code, causeCode] of [
    [missing, 'LIBFX_NATIVE_ARTIFACT_MISSING', 'MODULE_NOT_FOUND'],
    [pathToFileURL(broken), 'LIBFX_NATIVE_LOAD_FAILED', 'ERR_MODULE_NOT_FOUND'],
    [corrupt, 'LIBFX_NATIVE_LOAD_FAILED', 'ERR_DLOPEN_FAILED'],
  ]) {
    const options = { backend:'native', nativeAddon };
    const info = await getBackendInfo(options);
    assert.equal(info.backend, 'unavailable');
    const [{reason}] = info.attempts;
    assert.equal(reason.code, code);
    assert.equal(reason.causeCode, causeCode);
    assert.deepEqual(JSON.parse(JSON.stringify(info)), info);
    await assert.rejects(createGxEngine(options), {code:causeCode});
  }
  const incompatible = { libgxApiVersion:1, openCore() { assert.fail('incompatible addon started'); } };
  const probe = await getBackendInfo({ backend:'native', nativeAddon:incompatible });
  assert.equal(probe.attempts[0].reason.code, 'LIBFX_NATIVE_API_MISMATCH');
  await assert.rejects(createGxEngine({ backend:'native', nativeAddon:incompatible }),
    {code:'LIBFX_NATIVE_UNAVAILABLE', message:/expected API version 3/});
  await assert.rejects(createGxTerminal({ backend:'native', nativeAddon:false }), {code:'LIBFX_NATIVE_UNAVAILABLE'});
  await assert.rejects(createGxEngine({ backend:'wasm', wasm:join(dir,'missing.wasm') }), {code:'ENOENT'});
});

test('Node backend accepts default exports and asynchronous local modules', async t => {
  const dir = fs.mkdtempSync(join(tmpdir(), 'gx-esm-'));
  t.after(() => fs.rmSync(dir, { recursive:true, force:true }));
  const path = join(dir, 'terminal.mjs');
  fs.writeFileSync(path, 'await Promise.resolve(); export default { libgxApiVersion:3, createGxTerminal(){ return "ready"; } };');
  const url = pathToFileURL(path);
  for (const nativeAddon of [path, url, url.href, await import(url)]) {
    const options = {backend:'native', nativeAddon};
    assert.equal((await getBackendInfo({...options, surface:'terminal'})).backend, 'native');
    assert.equal(await createGxTerminal(options), 'ready');
  }
});

test('nonlocal file URLs preserve Node errors during probing and creation', {
  skip:process.platform === 'win32',
}, async () => {
  for (const [backend, key] of [['native','nativeAddon'], ['wasm','wasm']]) {
    const options = {backend, [key]:new URL('file://other-host/tmp/fixture.node')};
    const {attempts} = await getBackendInfo(options);
    assert.equal(attempts[0].reason.code, 'LIBFX_' + backend.toUpperCase() + '_LOAD_FAILED');
    assert.equal(attempts[0].reason.causeCode, 'ERR_INVALID_FILE_URL_HOST');
    await assert.rejects(createGxEngine(options), {code:'ERR_INVALID_FILE_URL_HOST'});
  }
});

test('automatic selection retries native startup with Wasm for engines and terminals', {skip:!assets, timeout:30000}, async t => {
  globalThis.fs = fs;
  await import(join(assets, 'wasm_exec.js'));
  const workspace = fs.mkdtempSync(join(tmpdir(), 'gx-start-'));
  t.after(() => fs.rmSync(workspace, {recursive:true, force:true}));
  const attempts = [];
  const failure = new Error('native initialization failed');
  const nativeAddon = {
    openCore() { attempts.push('agent'); throw failure; },
    async createGxTerminal() { attempts.push('terminal'); throw failure; },
  };
  const options = { nativeAddon, workspace, stateDir:join(workspace,'profile'), provider:'chat',
    model:'fixture', apiKey:'fixture', baseURL:'https://fixture.invalid/v1' };
  const engine = await createGxEngine({...options, wasm:join(assets,'gx-acp.wasm'), fetch:async () => new Response(
    'data: {"choices":[{"delta":{"content":"fallback ready"},"finish_reason":"stop"}]}\n\ndata: [DONE]\n\n',
    {headers:{'content-type':'text/event-stream'}})});
  try {
    const events = await Array.fromAsync(engine.prompt('hello'));
    assert.match(JSON.stringify(events), /fallback ready/);
  } finally { await engine.close(); }
  const terminal = await createGxTerminal({...options, backend:'auto', wasm:join(assets,'gx-term.wasm'),
    terminal:{cols:90, rows:24, write(){}, onData(){}, onResize(){}}});
  try {
    await terminal.interactive;
    terminal.write('/exit\r');
    assert.equal(await terminal.exited, 0);
  } finally { terminal.abort(); }
  assert.deepEqual(attempts, ['agent','terminal']);
});

test('explicit native selection, session resume and model errors never retry startup', async () => {
  for (const code of ['LIBFX_MODEL_UNSUPPORTED_FAST','LIBFX_MODEL_UNSUPPORTED_EFFORT','LIBFX_MODEL_METADATA_MISSING',undefined]) {
    const error = Object.assign(new Error('native startup'), {code});
    const fail = () => { throw error; };
    const options = {nativeAddon:{openCore:fail, createGxTerminal:fail}, workspace:'.', stateDir:'.',
      model:'fixture', wasm:new Uint8Array(1), backend:code ? 'auto' : 'native'};
    await assert.rejects(createGxEngine(options), e => e === error);
    await assert.rejects(createGxTerminal(options), e => e === error);
    await assert.rejects(createGxEngine({...options, backend:'auto', sessionId:'saved'}), e => e === error);
  }
});

test('failed automatic startup preserves both causes and skips fallback after cancellation', async () => {
  const failure = new Error('native failed');
  const options = {nativeAddon:{openCore() { throw failure; }}, workspace:'.', stateDir:'.',
    model:'fixture', wasm:new Uint8Array(1)};
  await assert.rejects(createGxEngine(options), error => error instanceof AggregateError &&
    error.errors[0] === failure && error.errors[1] instanceof WebAssembly.CompileError);
  await assert.rejects(createGxEngine({...options, signal:AbortSignal.abort()}), error => error === failure);
});
