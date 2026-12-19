// Exercise the same Web Streams entry point a browser host imports. Node
// supplies the Go filesystem adapter and a private workspace for this test.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import {mkdtemp, readFile, rm} from 'node:fs/promises';
import {tmpdir} from 'node:os';
import path from 'node:path';
import {pathToFileURL} from 'node:url';
import {serveACP} from '../browser.mjs';

globalThis.fs = fs;
globalThis.path = path;
await import(pathToFileURL(process.argv[2]));
const wasm = await WebAssembly.compile(await readFile(process.argv[3]));
const dir = await mkdtemp(path.join(tmpdir(), 'gx-acp-wasm-'));
try {
  const input = new TransformStream();
  const output = new TransformStream();
  const host = serveACP({wasm, workspace: dir, stateDir: path.join(dir, 'state'), model: 'fixture', apiKey: 'fixture'},
    input.readable, output.writable);
  const writer = input.writable.getWriter();
  const reader = output.readable.pipeThrough(new TextDecoderStream()).getReader();
  let buffered = '';
  async function request(id, method, params, errorCode) {
    const bytes = new TextEncoder().encode(JSON.stringify({jsonrpc:'2.0', id, method, params}) + '\n');
    await writer.write(bytes.subarray(0, 5));
    await writer.write(bytes.subarray(5));
    for (;;) {
      while (!buffered.includes('\n')) {
        const {done, value} = await reader.read();
        assert.ok(!done, 'runtime closed before replying');
        buffered += value;
      }
      const index = buffered.indexOf('\n');
      const frame = JSON.parse(buffered.slice(0, index));
      buffered = buffered.slice(index + 1);
      if (frame.id !== id) continue;
      assert.equal(frame.error?.code, errorCode, JSON.stringify(frame.error));
      return frame.result;
    }
  }
  const info = await request(1, 'initialize', {protocolVersion:1, clientCapabilities:{}, _meta:{fx:{terminal:false}}});
  assert.equal(info.protocolVersion, 1);
  const {sessionId} = await request(2, 'session/new', {cwd:dir, mcpServers:[]});
  assert.ok(sessionId);
  const snapshot = await request(3, 'libfx/checkpoint', {sessionId});
  assert.equal(Buffer.from(snapshot.checkpoint, 'base64').subarray(0, 4).toString(), 'FXCP');
  const second = await request(4, 'session/new', {});
  const listed = await request(5, 'session/list', {cwd:dir});
  assert.deepEqual(listed.sessions.map(row => row.sessionId).sort(), [sessionId, second.sessionId].sort());
  await request(6, 'session/close', {sessionId:second.sessionId});
  await request(7, 'session/load', {sessionId});
  assert.equal(await request(8, 'session/remove', {sessionId:second.sessionId}), null);
  await request(9, 'session/resume', {sessionId:second.sessionId}, -32602);
  await request(10, 'libfx/new', {sessionId:'../bad'}, -32602);
  await request(11, 'libfx/checkpoint', {sessionId});
  assert.equal(await request(12, 'session/remove', {sessionId}), null);
  await request(13, 'session/load', {sessionId}, -32602);
  assert.deepEqual(await request(14, 'session/list', {}), {sessions:[]});
  assert.equal((await request(15, 'libfx/new', {sessionId:'host-id'})).sessionId, 'host-id');
  await request(16, 'libfx/checkpoint', {sessionId:'host-id'});
  assert.deepEqual(await request(17, 'session/list', {}), {sessions:[]});
  await writer.close();
  while (!(await reader.read()).done) {}
  await host;
  const abort = new AbortController();
  const idleInput = new TransformStream();
  const idle = serveACP({wasm, workspace:dir, stateDir:dir, model:'fixture', signal:abort.signal},
    idleInput.readable, new WritableStream());
  const idleWriter = idleInput.writable.getWriter();
  await idleWriter.write(new Uint8Array(0));
  const reason = new Error('interrupt idle read');
  abort.abort(reason);
  await assert.rejects(idle, err => err === reason);
  console.log('WebAssembly ACP session exported a checkpoint and closed');
} finally {
  await rm(dir, {recursive:true, force:true});
}
