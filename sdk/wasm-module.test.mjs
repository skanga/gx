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

test('prompt validation preserves image sources and the bounds of a typed view', () => {
  const buffer = Uint8Array.of(0, 0xff, 0xd8, 0xff, 0);
  const view = new DataView(buffer.buffer, 1, 3);
  const blob = new Blob([view], {type:'image/jpeg'});
  const images = [view, '/9j/', blob].map(data => ({type:'image', mimeType:'image/jpeg', data}));
  const checked = wasm.checkPromptInput(images);
  assert.deepEqual(checked.map(image => [image.source, image.byteLength]), [['bytes', 3], ['base64', 3], ['blob', 3]]);
  assert.equal(checked[0].data.buffer, buffer.buffer);
  assert.equal(checked[0].data.byteOffset, 1);
  assert.equal(checked[1].data, '/9j/');
  assert.equal(checked[2].data, blob);
  assert.throws(() => wasm.checkPromptInput([{...images[0], data:{size:3, type:'image/jpeg'}}]), TypeError);
});

test('prompt validation omits oversized referenced pixels and defers resizing to execution', () => {
  const image = {type:'image', mimeType:'image/png', sourceRef:'asset', data:new Uint8Array(4 * 1024 * 1024)};
  assert.deepEqual(wasm.checkPromptInput([image]), [{type:'image', mimeType:'image/png', sourceRef:'asset'}]);
  const [resizable] = wasm.checkPromptInput([image], {resizeImage:() => assert.fail('validation invoked resizeImage')});
  assert.equal(resizable.byteLength, image.data.length);
  assert.throws(() => wasm.checkPromptInput([{type:'resource', resource:{uri:'file:///a'}}]), /empty/);
});

test('prompt errors identify the invalid field and preserve image size error precedence', () => {
  const check = image => wasm.checkPromptInput([{type:'text', text:'inspect'}, {type:'image', ...image}]);
  assert.throws(() => check({sourceRef:'bad\n', mimeType:''}), /block 1 sourceRef must be valid UTF-8/);
  assert.throws(() => check({data:null}), /block 1 requires base64 data/);
  assert.throws(() => check({data:new Uint8Array(4 * 1024 * 1024), mimeType:'image/custom'}),
    {name:'RangeError', message:/block 1 exceeds the .* per-image libfx limit/});
  assert.throws(() => check({sourceRef:'host:image', mimeType:'image/custom'}), /block 1 mimeType must be image\/png/);
});
