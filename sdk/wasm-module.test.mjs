import assert from 'node:assert/strict';
import test from 'node:test';
import {loadModule} from './wasm-module.mjs';
import * as wasm from './wasm.mjs';
import * as browser from './browser.mjs';
import * as node from './node.mjs';

const bytes = Uint8Array.of(0, 97, 115, 109, 1, 0, 0, 0);

test('SDK entry points expose the engine API version and runtime capability', () => {
  for (const entry of [wasm, browser, node]) {
    assert.equal(entry.gxSdkApiVersion, 2);
    assert.equal(entry.supportsJspi(), typeof WebAssembly.Suspending === 'function' && typeof WebAssembly.promising === 'function');
  }
  assert.equal(node.libgxApiVersion, 3);
  assert.equal(browser.libgxApiVersion, 3);
  assert.equal(wasm.createGxEngine, browser.createGxEngine);
  assert.equal(wasm.createGxTerminal, browser.createGxTerminal);
});

test('a source is compiled once, including a single-use response or promised bytes', async () => {
  for (const source of [bytes, bytes.buffer, Promise.resolve(bytes), new Response(bytes),
    new Response(bytes, {headers:{'Content-Type':'application/wasm'}})]) {
    const [first, second] = await Promise.all([loadModule(source), loadModule(source)]);
    assert.ok(first instanceof WebAssembly.Module);
    assert.equal(second, first);
    assert.equal(await loadModule(Promise.resolve(source)), first);
    assert.equal(await loadModule(first), first);
  }
});

test('a failed asset download can be retried and its compiled module reused', async t => {
  const url = new URL('https://fixture.invalid/core.wasm');
  let calls = 0;
  t.mock.method(globalThis, 'fetch', async input => {
    assert.equal(input, url.href);
    return ++calls === 1 ? new Response(null, {status:503}) : new Response(bytes);
  });
  await assert.rejects(loadModule(url), /503/);
  const module = await loadModule(url.href);
  assert.equal(await loadModule(url), module);
  assert.equal(calls, 2);
});
