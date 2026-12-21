import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { once } from 'node:events';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';
import test from 'node:test';
import {runInNewContext} from 'node:vm';
import { Duplex, PassThrough } from 'node:stream';
import { connectEngine } from '../node-engine.mjs';
import { openCore, createGxEngine, createGxAgent, memory, createMemoryPersistence, FxFencedError, FxJournalVersionError } from '../node.mjs';

test('native Node core initializes, creates a session and reopens it', { timeout: 10000 }, async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-node-workspace-'));
  const stateDir = await mkdtemp(join(tmpdir(), 'gx-node-profile-'));
  t.after(() => Promise.all([workspace, stateDir].map(path => rm(path, { recursive: true, force: true }))));
  let sessionId;
  for (const method of ['session/new', 'session/load']) {
    const stream = openCore({ nativeAddon: process.env.GX_NATIVE_ADDON, workspace, stateDir, baseURL: 'offline://fixture/v1', model: 'fixture', apiKey: 'fixture' });
    const messages = createInterface({ input: stream })[Symbol.asyncIterator]();
    let loadedSession;
    async function request(id, method, params, expectError = false) {
      stream.write(JSON.stringify({ jsonrpc: '2.0', id, method, params }) + '\n');
      for (;;) {
        const { value, done } = await messages.next();
        assert.ok(!done, 'unexpected EOF');
        const message = JSON.parse(value);
        if (message.method === 'session/update') {
          const update = message.params.update;
          if (update.sessionUpdate === 'session_info_update') loadedSession = message.params.sessionId;
        }
        if (message.id !== id) continue;
        if (expectError) {
          assert.ok(message.error);
          return message.error;
        }
        assert.equal(message.error, undefined, JSON.stringify(message.error));
        return message.result;
      }
    }
    try {
      const capabilities = await request(1, 'initialize', { protocolVersion: 1, clientCapabilities: {} });
      assert.equal(capabilities.protocolVersion, 1);
      const result = await request(2, method, { cwd: workspace, mcpServers: [], sessionId });
      if (!sessionId) {
        sessionId = result.sessionId;
        assert.ok(sessionId);
        await request(3, 'session/prompt', { sessionId, prompt: [{ type: 'text', text: 'Remember the offline request.' }] }, true);
      } else {
        assert.equal(loadedSession, sessionId);
      }
    } finally {
      const closed = once(stream, 'close');
      stream.end();
      await closed;
    }
  }
});

test('createGxEngine passes normalized host instructions to the core', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'gx-instructions-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const nativeAddon = join(dir, 'capture.cjs');
  await writeFile(nativeAddon, `exports.openCore = raw => {
    const config = JSON.parse(raw);
    throw Object.assign(new Error('captured'), { config });
  };`);
  const options = { backend: 'native', nativeAddon, workspace: dir, stateDir: dir };
  for (const [value, expected] of [[undefined, ''], [[], ''], [' host ', ' host '],
    [['one', '', 'two'], 'one\n\ntwo'], ['é'.repeat(32768), 'é'.repeat(32768)]]) {
    await assert.rejects(createGxEngine({ ...options, instructions: value }), error =>
      error.message === 'captured' && error.config.hostInstructions === expected);
  }
  for (const value of [null, {}, 1, ['a', null]]) {
    await assert.rejects(createGxEngine({ ...options, instructions: value }), TypeError);
  }
  await assert.rejects(createGxEngine({ ...options, instructions: ['é'.repeat(32768), 'b'] }), RangeError);
  await assert.rejects(createGxEngine({ ...options, systemPrompt: 'legacy' }), error =>
    error.config.systemPrompt === 'legacy' && error.config.hostInstructions === undefined);
});

test('createGxEngine runs the image hook before submitting the native turn', { timeout: 10000 }, async t => {
  const dir = await mkdtemp(join(tmpdir(), 'gx-resize-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const options = { nativeAddon: process.env.GX_NATIVE_ADDON, workspace: dir, stateDir: join(dir, 'state'), model: 'fixture', apiKey: 'fixture' };
  await assert.rejects(createGxEngine({ ...options, resizeImage: null }), /resizeImage must be a function/);
  let calls = 0;
  const engine = await createGxEngine({ ...options, resizeImage({ bytes, mimeType }) {
    assert.equal(bytes.constructor, Uint8Array);
    assert.equal(mimeType, 'image/custom');
    calls++;
    throw new Error('conversion unavailable');
  } });
  try {
    const turn = engine.prompt([{ type: 'image', data: 'AQID', mimeType: 'image/custom' }]);
    await assert.rejects(turn.result, /conversion unavailable/);
    assert.equal(calls, 1);
    assert.equal(engine.resume(), null);
  } finally {
    await engine.close();
  }
});

test('createGxEngine cancels a turn and releases the native core', { timeout: 10000 }, async t => {
  const dir = await mkdtemp(join(tmpdir(), 'gx-engine-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const events = [];
  const engine = await createGxEngine({
    nativeAddon: process.env.GX_NATIVE_ADDON, workspace: dir, stateDir: join(dir, 'state'),
    baseURL: 'offline://fixture/v1', model: 'fixture', apiKey: 'fixture',
    onEvent: e => events.push(e.type),
  });
  try {
    const turn = engine.prompt('Wait', { signal: AbortSignal.abort() });
    assert.equal((await turn.result).stopReason, 'cancelled');
    assert.ok(events.includes('runtime.ready'));
    const next = engine.followUp('Try the offline provider again.');
    assert.deepEqual(await next.accepted, { id: next.id });
    const queued = await next;
    assert.equal(queued.id, next.id);
    await assert.rejects(queued.result, /provider connection failed/);
    assert.equal(engine.resume(), null);
  } finally {
    await engine.close();
  }
  assert.throws(() => engine.prompt('Again'), /closed/);
});

test('native checkpoints restore in a fresh profile and detect corruption', { timeout: 10000 }, async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-checkpoint-'));
  t.after(() => rm(workspace, { recursive: true, force: true }));
  const options = { nativeAddon: process.env.GX_NATIVE_ADDON, workspace, stateDir: join(workspace, 'source'), model: 'fixture', apiKey: 'fixture' };
  const source = await createGxEngine(options);
  let bytes;
  try {
    bytes = await source.checkpoint();
    assert.ok(bytes instanceof Uint8Array);
  } finally {
    await source.close();
  }
  const target = { ...options, stateDir: join(workspace, 'target') };
  const restored = await createGxEngine({ ...target, checkpoint: bytes });
  try {
    assert.deepEqual(await restored.checkpoint(), bytes);
  } finally {
    await restored.close();
  }
  bytes[bytes.length - 1] ^= 1;
  await assert.rejects(createGxEngine({ ...target, checkpoint: bytes }), /invalid engine checkpoint/);
  await assert.rejects(createGxEngine({ ...target, checkpoint: new Uint8Array(4 * 1024 * 1024 + 1) }), /too large/);
});

test('native Node opens fx journal snapshots and distinguishes newer formats', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-snapshot-'));
  t.after(() => rm(workspace, { recursive: true, force: true }));
  const options = { workspace, stateDir: join(workspace, 'state'), model: 'fixture', apiKey: 'fixture',
    nativeAddon: process.env.GX_NATIVE_ADDON, baseURL: 'offline://fixture/v1' };
  const fixtures = new URL('../../internal/session/testdata/', import.meta.url);
  const snapshot = await readFile(new URL('journal-closed-one.fxsn', fixtures));
  const engine = await createGxEngine({ ...options, journalSnapshot: snapshot });
  try {
    assert.equal(engine.resume(), null);
    assert.equal((await engine.prompt('duplicate', { turnId: 'closed-one' }).result).stopReason, 'end_turn');
  } finally { await engine.close(); }
  const checkpoint = await readFile(new URL('engine-v2.fxcp', fixtures));
  const newer = error => error instanceof FxJournalVersionError && error.code === 'FX_JOURNAL_VERSION';
  snapshot[4] = 127;
  const corrupt = Buffer.from(checkpoint);
  corrupt.writeUInt16LE(1, 6);
  await assert.rejects(createGxEngine({ ...options, checkpoint: corrupt }), /invalid engine checkpoint/);
  checkpoint.writeUInt16LE(127, 4);
  await assert.rejects(createGxEngine({ ...options, journalSnapshot: snapshot }), newer);
  await assert.rejects(createGxEngine({ ...options, checkpoint }), newer);
  await assert.rejects(createGxEngine({ ...options, journalSnapshot: snapshot, checkpoint }), TypeError);
});

test('opening a persisted journal reports malformed, out-of-order and oversized history', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-journal-errors-'));
  t.after(() => rm(workspace, { recursive: true, force: true }));
  const options = { workspace, stateDir: join(workspace, 'state'), nativeAddon: process.env.GX_NATIVE_ADDON,
    model: 'fixture', apiKey: 'fixture', baseURL: 'offline://fixture/v1' };
  async function restore(events) {
    const data = Buffer.from(JSON.stringify({ format: 'libfx-journal-v1', events }));
    return createGxEngine({ ...options, persistence: {
      load: async () => ({ journal: [{ cursor: 'first', data }] }),
      append: async () => assert.fail('restore appended to the source'),
    } });
  }
  const event = { v: 1, seq: 1, turn: 1, type: 'history_replaced', data: [] };
  await assert.rejects(restore([event, event]), {code: 'FX_JOURNAL_INVALID', message: /out of order/});
  await assert.rejects(restore([{...event, type: 'unknown'}]), {code: 'FX_JOURNAL_INVALID'});
  await assert.rejects(restore([{...event, data: Array(1025).fill({})}]), {code: 'FX_JOURNAL_TOO_LARGE'});
  await assert.rejects(restore([{...event, padding: 'x'.repeat(4 * 1024 * 1024)}]), {code: 'FX_JOURNAL_TOO_LARGE'});
  await assert.rejects(restore([{...event, v: 6}]), FxJournalVersionError);
  await (await restore([event])).close();
});

test('a stale engine and its event iterator report the same fenced append', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-journal-fence-'));
  t.after(() => rm(workspace, { recursive: true, force: true }));
  const persistence = createMemoryPersistence();
  const engine = await createGxEngine({ workspace, stateDir: join(workspace, 'state'),
    model: 'fixture', apiKey: 'fixture', baseURL: 'offline://fixture/v1',
    nativeAddon: process.env.GX_NATIVE_ADDON, persistence });
  try {
    await persistence.append({ expected: null, idempotencyKey: 'other-writer', barrier: true,
      data: Buffer.from(JSON.stringify({format: 'libfx-journal-v1', events: []})) });
    const turn = engine.prompt('Read the file.');
    const fenced = error => error.code === 'FX_JOURNAL_APPEND_FAILED' && error.cause instanceof FxFencedError;
    await Promise.all([
      assert.rejects(turn.result, fenced),
      assert.rejects(async () => { for await (const _ of turn) {} }, fenced),
    ]);
    assert.equal(persistence.records.length, 1);
    assert.throws(() => engine.prompt('Retry on the stale engine.'), fenced);
  } finally { await engine.close(); }
});

test('reopening a journal identifies missing images and preserves storage failures', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-missing-image-'));
  t.after(() => rm(workspace, { recursive: true, force: true }));
  const snapshot = await readFile(new URL('../../internal/session/testdata/journal-open-image.fxsn', import.meta.url));
  const pixels = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=', 'base64');
  const name = createHash('sha256').update(pixels).digest('hex');
  const store = createMemoryPersistence();
  await store.saveCheckpoint({ through: 'saved', data: snapshot });
  const open = () => createGxEngine({ workspace, stateDir: join(workspace, 'state'), nativeAddon: process.env.GX_NATIVE_ADDON,
    model: 'fixture', apiKey: 'fixture', baseURL: 'offline://fixture/v1', persistence: store });
  const missing = error => error.code === 'FX_JOURNAL_IMAGE_MISSING' && error.image === name && error.message.includes(name);
  await assert.rejects(open(), missing);
  const images = { get() { return null; }, put() { assert.fail('restore wrote an image'); } };
  store[Symbol.for('libfx.persistenceImages')] = images;
  await assert.rejects(open(), missing);
  for (const bytes of [Buffer.alloc(0), Buffer.alloc(1), Buffer.alloc(pixels.length)]) {
    images.get = () => bytes;
    await assert.rejects(open(), {code: 'FX_JOURNAL_IMAGE_MISSING', image: name, message: 'libfx image does not match its name'});
  }
  images.get = () => 'invalid bytes';
  await assert.rejects(open(), TypeError);
  const offline = Object.assign(new Error('unavailable'), {code: 'STORE_OFFLINE'});
  images.get = async () => { throw offline; };
  await assert.rejects(open(), error => error === offline);
  let reads = 0;
  images.get = digest => { assert.equal(digest, name); reads++; return pixels; };
  await (await open()).close();
  assert.equal(reads, 1);
  assert.equal(store.records.length, 0);
});

test('Node restores fx host images once by digest', { timeout: 10000 }, async t => {
  const dir = await mkdtemp(join(tmpdir(), 'gx-node-image-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const fixtures = new URL('../../internal/session/testdata/', import.meta.url);
  const options = {
    nativeAddon: process.env.GX_NATIVE_ADDON, workspace: dir, stateDir: join(dir, 'state'),
    model: 'fixture', apiKey: 'fixture', checkpoint: await readFile(new URL('engine-v3-named.fxcp', fixtures)),
  };
  const pixels = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jfaUAAAAASUVORK5CYII=', 'base64');
  const digest = createHash('sha256').update(pixels).digest('hex');
  let reads = 0;
  const engine = await createGxEngine({ ...options, async readCheckpointImage(name) {
    assert.equal(name, digest);
    reads++;
    const padded = Buffer.concat([Buffer.of(42), pixels, Buffer.of(43)]);
    return new DataView(padded.buffer, padded.byteOffset + 1, pixels.length);
  }});
  try {
    const portable = Buffer.from(await engine.checkpoint());
    assert.equal(portable.readUInt16LE(4), 2);
    assert.ok(portable.includes(pixels));
    assert.ok(portable.includes(pixels.toString('base64')));
    assert.equal(reads, 1);
  } finally {
    await engine.close();
  }
  const named = await createGxEngine({ ...options, readCheckpointImage: () => pixels,
    writeCheckpointImage() { throw new Error('restored image already stored'); },
  });
  try {
    const exported = Buffer.from(await named.checkpoint());
    assert.equal(exported.readUInt16LE(4), 3);
    assert.ok(exported.includes(Buffer.from(digest)));
    assert.ok(!exported.includes(pixels));
  } finally {
    await named.close();
  }
  const persistence = createMemoryPersistence();
  const header = Buffer.alloc(22);
  header.write('FXSN');
  header[4] = 1;
  header.writeBigUInt64LE(1n, 5);
  header.writeBigUInt64LE(2n, 13);
  const { cursor } = await persistence.append({expected:null, idempotencyKey:'prefix', data:new Uint8Array()});
  await persistence.saveCheckpoint({through:cursor, data:Buffer.concat([header, options.checkpoint])});
  let puts = 0, gets = 0;
  persistence[Symbol.for('libfx.persistenceImages')] = {
    get(name) { assert.equal(name, digest); gets++; return pixels; },
    put(name) { assert.equal(name, digest); puts++; throw new Error('image store unavailable'); },
  };
  const durable = await createGxEngine({ ...options, checkpoint:undefined, persistence });
  try {
    assert.equal(gets, 1);
    const turn = durable.prompt([{type:'image', data:pixels, mimeType:'image/png'}]);
    await assert.rejects(turn.result, /image store unavailable/);
    assert.equal(puts, 1);
    assert.equal(persistence.records.length, 1);
  } finally {
    await durable.close();
  }
  // This fx fixture refers to the same pixels in a prompt and a later tool
  // result. A one-image window keeps only the tool occurrence.
  for (const limit of [{ images: 1 }, { bytes: pixels.length - 1 }]) {
    let reads = 0;
    const narrow = await createGxEngine({ ...options, [Symbol.for('libfx.imageWindow')]: limit,
      readCheckpointImage(name) {
        reads++;
        assert.equal(name, digest);
        if (limit.bytes) throw new Error('evicted image is missing');
        return pixels;
      },
      writeCheckpointImage() { throw new Error('restore must not write pixels'); },
    });
    try {
      const exported = Buffer.from(await narrow.checkpoint());
      const history = JSON.parse(exported.subarray(48, 48 + exported.readUInt32LE(44))).history;
      assert.equal(history[0].user.images[0].dropped, true);
      const toolImage = history[0].execution.tool_steps[0].tool_results[0].tool_images[0];
      assert.equal(toolImage.source_ref, 'screen:1');
      if (limit.bytes) assert.equal(toolImage.dropped, true);
      else {
        assert.equal(toolImage.inline_ref, digest);
        assert.equal(toolImage.inline_size, pixels.length);
        assert.equal(toolImage.data, undefined);
      }
      assert.equal(reads, limit.bytes ? 0 : 1);
    } finally {
      await narrow.close();
    }
  }
  await assert.rejects(createGxEngine({ ...options, readCheckpointImage: () => null }), /no image/);
  await assert.rejects(createGxEngine({ ...options, readCheckpointImage: () => Buffer.alloc(pixels.length) }), /invalid engine checkpoint/);
  await assert.rejects(createGxEngine({ ...options, readCheckpointImage: async () => { throw new Error('store offline'); } }), /store offline/);
  const dropped = await createGxEngine({
    ...options, checkpoint: await readFile(new URL('engine-v3-dropped.fxcp', fixtures)),
    readCheckpointImage() { throw new Error('read a discarded image'); },
  });
  await dropped.close();
});

test('Node checkpoint transfer retains interrupted calls and their partial replies', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'gx-interrupted-checkpoint-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const fixture = new URL('../../internal/session/testdata/engine-v2-interrupted.fxcp', import.meta.url);
  let checkpoint = await readFile(fixture);
  for (const profile of ['first', 'second']) {
    const engine = await createGxEngine({
      nativeAddon: process.env.GX_NATIVE_ADDON, workspace: dir, stateDir: join(dir, profile),
      model: 'fixture', apiKey: 'fixture', checkpoint,
    });
    try {
      checkpoint = Buffer.from(await engine.checkpoint());
      const history = JSON.parse(checkpoint.subarray(48, 48 + checkpoint.readUInt32LE(44))).history;
      assert.deepEqual(history.map(t => t.kind), ['interrupted', 'interrupted', 'interrupted']);
      assert.equal(history[0].assistant, null);
      assert.equal(history[1].assistant, 'working');
      assert.equal(history[1].tool_call.id, 'pending');
      assert.equal(history[1].execution.tool_steps[0].tool_results[0].output, 'found');
      assert.equal(history[2].cancelled_command.output_replay.framed_bytes, 31);
    } finally {
      await engine.close();
    }
  }
});

test('Node reports changed checkpoint metadata and stamps the current runtime', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'gx-checkpoint-meta-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const fixture = new URL('../../internal/session/testdata/engine-v2-metadata.fxcp', import.meta.url);
  const changes = [];
  const options = {
    nativeAddon: process.env.GX_NATIVE_ADDON, workspace: dir, stateDir: join(dir, 'state'),
    model: { id: 'fixture-B', effort: 'high', fast: false }, apiKey: 'fixture', onEvent(event) {
      if (event.type === 'checkpoint.mismatch') changes.push(event);
    },
  };
  const engine = await createGxEngine({ ...options, checkpoint: await readFile(fixture) });
  let checkpoint;
  try {
    assert.equal(changes.length, 1);
    assert.deepEqual(changes[0].changed, ['libfxVersion', 'toolSchemaHash', 'model']);
    assert.equal(changes[0].sessionId, engine.sessionId);
    assert.deepEqual(changes[0].saved, { libfxVersion: '2', toolSchemaHash: 'schema-A', model: 'fixture-A' });
    assert.equal(changes[0].current.model, 'fixture-B');
    checkpoint = await engine.checkpoint();
  } finally {
    await engine.close();
  }
  const restored = await createGxEngine({ ...options, checkpoint });
  await restored.close();
  assert.equal(changes.length, 1);
  const tools = { lookup: { description: 'Lookup', inputSchema: { type: 'object' }, execute() {} } };
  const changed = await createGxEngine({ ...options, checkpoint, tools });
  try {
    assert.deepEqual(changes[1].changed, ['toolSchemaHash']);
    assert.notEqual(changes[1].current.toolSchemaHash, changes[1].saved.toolSchemaHash);
    checkpoint = await changed.checkpoint();
  } finally { await changed.close(); }
  const same = await createGxEngine({ ...options, checkpoint, tools: [{ name: 'lookup', ...tools.lookup }] });
  await same.close();
  assert.equal(changes.length, 2);
});

test('a withdrawn editor permission aborts only its own confirmation', { timeout: 5000 }, async () => {
  const requests = new PassThrough();
  const responses = new PassThrough();
  const stream = Duplex.from({ writable: requests, readable: responses });
  const frames = createInterface({ input: requests })[Symbol.asyncIterator]();
  const next = async () => JSON.parse((await frames.next()).value);
  const send = frame => responses.write(JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n');
  const confirmations = new Map();
  const connect = connectEngine(stream, {
    workspace: process.cwd(),
    confirm(params, signal) {
      return new Promise(resolve => confirmations.set(params.toolCall.toolCallId, { signal, resolve }));
    },
  });
  try {
    send({ id: (await next()).id, result: { agentInfo: {} } });
    send({ id: (await next()).id, result: { sessionId: 'test' } });
    const engine = await connect;
    const turn = engine.prompt('inspect');
    const prompt = await next();
    const ask = id => send({ id, method: 'session/request_permission', params: {
      sessionId: 'test', toolCall: { toolCallId: id }, options: [{ optionId: 'allow_once' }],
    } });
    ask(41);
    ask(42);
    send({ method: '$/cancel_request', params: { requestId: 41 } });
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(confirmations.get(41).signal.aborted, true);
    assert.equal(confirmations.get(42).signal.aborted, false);
    confirmations.get(41).resolve(true);
    confirmations.get(42).resolve(true);
    const answer = await next();
    assert.equal(answer.id, 42);
    assert.equal(answer.result.outcome.optionId, 'allow_once');
    send({ id: prompt.id, result: { stopReason: 'end_turn', usage: {} } });
    assert.equal((await turn.result).stopReason, 'end_turn');
  } finally {
    responses.end();
    requests.end();
  }
});

async function editorFixture(t, options = {}) {
  const requests = new PassThrough();
  const responses = new PassThrough();
  t.after(() => { responses.end(); requests.end(); });
  const frames = createInterface({ input: requests })[Symbol.asyncIterator]();
  const next = async () => JSON.parse((await frames.next()).value);
  const wire = frame => JSON.stringify({ jsonrpc: '2.0', ...frame }) + '\n';
  const send = frame => responses.write(wire(frame));
  const stream = Duplex.from({ writable: requests, readable: responses });
  const connected = connectEngine(stream, {
    workspace: process.cwd(), ...options,
  });
  send({ id: (await next()).id, result: { agentInfo: {} } });
  send({ id: (await next()).id, result: { sessionId: 'fixture', ...(options.observer && {_meta:{fx:{hooksVersion:1}}}) } });
  return { engine: await connected, next, send, wire, responses, stream };
}

test('a slow turn reader bounds unread output and cancellation releases the pipe', { timeout: 10000 }, async t => {
  let pressure, discarded, cancelOnPressure, turn, confirmations = 0;
  const { engine, next, send, wire, responses } = await editorFixture(t, {
    confirm() { confirmations++; return true; },
    onEvent(event) {
      if (event.type === 'output.backpressure') {
        pressure.resolve(event);
        if (cancelOnPressure) turn.cancel();
      }
      if (event.type === 'output.discarded') discarded = event.bytes;
    },
  });
  const delta = text => wire({ method: 'session/update', params: { sessionId: 'fixture',
    update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text } } } });
  for (const [part, count, cancel] of [['界', 300, false], ['😀'.repeat(4096), 80, true]]) {
    pressure = Promise.withResolvers();
    cancelOnPressure = cancel;
    turn = engine.prompt('stream');
    const prompt = await next();
    const payload = Array.from({ length: count }, (_, i) => part + i);
    const permission = cancel ? wire({ id: 41, method: 'session/request_permission', params: {
      sessionId: 'fixture', toolCall: { toolCallId: 'late' }, options: [{ optionId: 'allow_once' }],
    } }) : '';
    responses.write(payload.map(delta).join('') + permission +
      wire({ id: prompt.id, result: { stopReason: 'end_turn', usage: {} } }));
    const { bufferedBytes, bufferedEvents } = await pressure.promise;
    assert.ok(bufferedBytes <= 1024 * 1024);
    if (cancel) {
      assert.ok(bufferedEvents > 0 && bufferedEvents < 80);
      assert.equal((await next()).method, 'session/cancel');
      assert.equal((await turn.result).stopReason, 'cancelled');
      assert.ok(discarded > 0);
      assert.equal(confirmations, 0);
    } else {
      assert.equal(bufferedEvents, 256);
      const received = [];
      for await (const event of turn) received.push(event.delta);
      assert.deepEqual(received, payload);
      assert.equal((await turn.result).stopReason, 'end_turn');
    }
  }
  // One frame may exceed the unread-byte budget. Split it inside a UTF-8
  // character to exercise framing independently from the event limit.
  turn = engine.prompt('one large frame');
  const largePrompt = await next();
  const text = '界'.repeat(400000);
  const bytes = Buffer.from(delta(text));
  const split = bytes.indexOf(Buffer.from('界')) + 1;
  responses.write(bytes.subarray(0, split));
  await new Promise(resolve => setImmediate(resolve));
  responses.write(bytes.subarray(split));
  send({ id: largePrompt.id, result: { stopReason: 'end_turn', usage: {} } });
  const largeReader = turn[Symbol.asyncIterator]();
  assert.equal((await largeReader.next()).value.delta, text);
  assert.equal((await largeReader.next()).done, true);
});

test('host callbacks receive cancellation and reject calls for another session', async t => {
  const called = Promise.withResolvers(), release = Promise.withResolvers();
  let invocations = 0;
  const { engine, next, send } = await editorFixture(t, { tools: [{
    name: 'lookup', description: 'Look up a value', inputSchema: { type: 'object' },
    async execute(input, { signal }) {
      invocations++;
      if (input.fail) throw new Error('lookup failed');
      called.resolve(signal);
      return release.promise;
    },
  }] });
  const turn = engine.prompt('lookup');
  const prompt = await next();
  function call(id, sessionId, input) {
    send({ id, method: 'libfx/tool_call', params: { name: 'lookup', sessionId, input, toolCallId: String(id) } });
  }
  call(11, 'other', {});
  assert.equal((await next()).result.isError, true);
  assert.equal(invocations, 0);
  call(12, 'fixture', { fail: true });
  assert.deepEqual((await next()).result, { content: 'lookup failed', isError: true });
  call(13, 'fixture', {});
  const signal = await called.promise;
  turn.cancel();
  assert.equal(signal.aborted, true);
  assert.equal((await next()).method, 'session/cancel');
  release.resolve('late result');
  send({ id: prompt.id, result: { stopReason: 'cancelled' } });
  assert.equal((await turn.result).stopReason, 'cancelled');
  const again = engine.prompt('again');
  const nextPrompt = await next();
  assert.equal(nextPrompt.method, 'session/prompt');
  send({ id: nextPrompt.id, result: { stopReason: 'end_turn' } });
  await again.result;
});

test('tool starts carry either full arguments or a UTF-8 preview', async t => {
  const { engine, next, send } = await editorFixture(t);
  const turn = engine.prompt('tool previews');
  const previewPrompt = await next();
  const exact = { v: 'x'.repeat(65536 - Buffer.byteLength(JSON.stringify({ v: '' }))) };
  const inputs = [exact, { v: exact.v + 'x' }, { v: '😀'.repeat(40000) }, null];
  for (const [index, rawInput] of inputs.entries()) {
    send({ method: 'session/update', params: { sessionId: 'fixture', update: {
      sessionUpdate: 'tool_call', toolCallId: String(index), toolName: 'probe', rawInput,
    } } });
  }
  send({ id: previewPrompt.id, result: { stopReason: 'end_turn', usage: {} } });
  const previews = [];
  for await (const event of turn) previews.push(event);
  assert.equal(previews.length, inputs.length);
  assert.deepEqual(previews[0], { type: 'tool_start', id: '0', name: 'probe', input: exact });
  assert.deepEqual(previews[3], { type: 'tool_start', id: '3', name: 'probe' });
  for (const index of [1, 2]) {
    const preview = previews[index];
    assert.equal(preview.inputTruncated, true);
    assert.equal('input' in preview, false);
    assert.ok(JSON.stringify(inputs[index]).startsWith(preview.inputPreview));
    assert.ok(Buffer.byteLength(preview.inputPreview) <= 65536);
    assert.ok(Buffer.byteLength(preview.inputPreview) > 65532);
  }
});

test('throwing into the event iterator cancels a pending read', async t => {
  const { engine, next, send } = await editorFixture(t);
  const turn = engine.prompt('wait');
  const prompt = await next();
  const reader = turn[Symbol.asyncIterator]();
  const pending = reader.next();
  const reason = new Error('stop reading');
  await assert.rejects(reader.throw(reason), err => err === reason);
  assert.equal((await next()).method, 'session/cancel');
  send({ id: prompt.id, result: { stopReason: 'cancelled', usage: {} } });
  assert.equal((await pending).done, true);
});

test('the SDK reports fx stop reasons and optional usage counters', async t => {
  const { engine, next, send } = await editorFixture(t);
  for (const [wireName, sdkName] of [
    ['end_turn', 'end_turn'], ['max_tokens', 'max_output_tokens'],
    ['max_turn_requests', 'max_model_turns'], ['refusal', 'refused'],
    ['cancelled', 'cancelled'], ['yielded', 'yielded'],
  ]) {
    const turn = engine.prompt('check the outcome');
    const { id } = await next();
    send({ id, result: { stopReason: wireName, usage: { inputTokens: 0, outputTokens: 23,
      cacheReadTokens: null, reasoningTokens: 1.5, total: 23 } } });
    assert.deepEqual(await turn.result, { stopReason: sdkName, usage: { inputTokens: 0, outputTokens: 23 } });
  }
});

test('durable native sessions require declared tool idempotency and preserve the stored failure on retry', {timeout: 10000}, async t => {
  const dir = await mkdtemp(join(tmpdir(), 'gx-durable-agent-'));
  t.after(() => rm(dir, {recursive: true, force: true}));
  const options = { nativeAddon: process.env.GX_NATIVE_ADDON, workspace: dir, stateDir: join(dir, 'profile'),
    model: 'fixture', apiKey: 'fixture', baseURL: 'offline://fixture/v1', durability: memory(), handOffOnSigterm: false };
  assert.throws(() => createGxAgent({ ...options, tools: {
    job: { description: 'job', inputSchema: {}, execute() {} },
  } }), /idempotent/);
  const agent = createGxAgent(options);
  try {
    const session = agent.session('offline');
    assert.throws(() => session.prompt(''), /empty/);
    const initial = await session.prompt('Try the offline provider.', {messageId: 'offline-1'}).result;
    assert.equal(initial.stopReason, 'error');
    const retry = await session.prompt('Try the offline provider.', {messageId: 'offline-1'}).result;
    assert.equal(retry.repeated, true);
    assert.deepEqual(retry.error, initial.error);
  } finally { await agent.close(); }
});

test('native engine opens a custom provider and applies its model definition', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-custom-provider-'));
  t.after(() => rm(workspace, {recursive:true, force:true}));
  const provider = { name:'local', baseUrl:'https://models.invalid/v1', models:{ local:{ contextWindow:8192, maxOutputTokens:256 } } };
  const options = { nativeAddon:process.env.GX_NATIVE_ADDON, workspace, stateDir:join(workspace,'profile'), model:'local', provider };
  const engine = await createGxEngine(options);
  assert.ok(engine.sessionId);
  await engine.close();
  await assert.rejects(createGxEngine({...options, provider:{...provider, baseUrl:'https://bad_host.invalid/v1'}}), /base_url/);
  await assert.rejects(createGxEngine({...options, provider:{...provider, models:{local:{request:{messages:[]}}}}}), /messages/);
});

test('unsupported model options reject session creation with the capability and model', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-sdk-capability-'));
  t.after(() => rm(workspace, {recursive: true, force: true}));
  const provider = { name: 'local', baseUrl: 'https://models.invalid/v1',
    modelDefaults: {reasoningEfforts: {low: {}, high: {}}} };
  const options = {nativeAddon: process.env.GX_NATIVE_ADDON, workspace, stateDir: join(workspace, 'profile'), provider};
  for (const [capability, value] of [['effort', 'max'], ['fast', true], ['ultrafast', true]]) {
    await assert.rejects(createGxEngine({...options, model: {id: 'fixture', [capability]: value}}), error => {
      assert.equal(error.code, 'LIBFX_MODEL_UNSUPPORTED_' + capability.toUpperCase());
      assert.equal(error.capability, capability);
      assert.equal(error.model, 'fixture');
      if (capability === 'effort') assert.match(error.message, /low, high/);
      return true;
    });
  }
  const engine = await createGxEngine({...options, model: {id: 'fixture-fast', effort: 'default', fast: true, ultrafast: false}});
  await engine.close();
});

test('a third crash ends the restored turn and preserves the crash_loop error', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-sdk-crash-loop-'));
  t.after(() => rm(workspace, {recursive: true, force: true}));
  const options = {workspace, stateDir: join(workspace, 'state'), model: 'fixture', apiKey: 'fixture',
    nativeAddon: process.env.GX_NATIVE_ADDON, baseURL: 'offline://fixture/v1'};
  const first = createMemoryPersistence();
  const source = await createGxEngine({...options, persistence: first});
  try {
    await assert.rejects(source.prompt('Remember this.', {turnId: 'crashing'}).result, /provider connection failed/);
  } finally { await source.close(); }

  const eventsOf = store => store.records.flatMap(record => JSON.parse(Buffer.from(record.data)).events);
  const progress = eventsOf(first).find(event => event.type === 'turn_progress');
  assert.ok(progress);
  const events = [progress, ...[1, 2].map(crashes => ({
    v: progress.v, seq: progress.seq + crashes, turn: progress.turn, type: 'turn_resumed', data: {crashes},
  }))];
  const persistence = createMemoryPersistence();
  await persistence.append({expected: null, idempotencyKey: 'crashed', barrier: true,
    data: Buffer.from(JSON.stringify({format: 'libfx-journal-v1', events}))});
  const open = () => createGxEngine({...options, persistence});
  const resumed = await open();
  try {
    const turn = resumed.resume();
    const guard = {code: 'crash_loop', message: /crashed gx three times/};
    await Promise.all([assert.rejects(turn.result, guard),
      assert.rejects(async () => { for await (const _ of turn) {} }, guard)]);
    assert.equal(resumed.resume(), null);
  } finally { await resumed.close(); }
  const saved = eventsOf(persistence);
  assert.deepEqual(saved.filter(event => event.type === 'turn_resumed').map(event => event.data.crashes), [1, 2, 3]);
  assert.equal(saved.at(-1).type, 'turn_committed');
  assert.equal(saved.at(-1).data.kind, 'interrupted');
  const later = await open();
  try { assert.equal(later.resume(), null); } finally { await later.close(); }
});

test('SDK observers receive native turn events and committed journal receipts', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-observe-'));
  t.after(() => rm(workspace, {recursive: true, force: true}));
  const options = {workspace, stateDir: join(workspace, 'state'), nativeAddon: process.env.GX_NATIVE_ADDON,
    model: 'fixture', apiKey: 'fixture', baseURL: 'offline://fixture/v1'};
  await assert.rejects(createGxEngine({...options, observe: {}, hooks: {}}), /observe or hooks/);
  for (const captureContent of [false, true]) {
    const events = [], errors = [], persistence = createMemoryPersistence();
    const observer = {
      captureContent,
      parent: {rootSessionId:'root', sessionId:'parent', turnId:'outer', callId:'delegate'},
      async onEvent(event) {
        events.push(event);
        if (event.type === 'turn.start') throw new Error('observer failed');
      },
      onError(error) { errors.push(error.message); throw Error('ignored'); },
    };
    const engine = await createGxEngine({...options, persistence, [captureContent ? 'hooks' : 'observe']: observer});
    try {
      await assert.rejects(engine.prompt('private input', {turnId:'observed'}).result, /provider connection failed/);
      const start = events.find(event => event.type === 'turn.start');
      assert.equal(start.sessionId, engine.sessionId);
      assert.equal(start.turnId, 'observed');
      assert.equal(start.parentCallId, 'delegate');
      assert.equal(start.rootSessionId, 'root');
      assert.equal(start.data.input, captureContent ? 'private input' : undefined);
      if (!captureContent) assert.ok(!JSON.stringify(events).includes('private input'));
      assert.deepEqual(errors, ['observer failed']);
      assert.equal(events.find(event => event.type === 'turn.end').data.outcome, 'failed');
      assert.deepEqual(events[0].data, {cursor:null, lastSeq:0, resumable:false, openTurnId:null, lastTurnId:null});
      const receipts = events.filter(event => event.type === 'journal.commit');
      assert.deepEqual(receipts.map(event => event.data.cursor), persistence.records.map(record => record.cursor));
      assert.ok(receipts.length > 0);
    } finally { await engine.close(); }
  }
});

test('an observed host tool links waits, MCP operations and child sessions to its call', async t => {
  const captured = [], diagnosticHooks = [];
  const {engine, next, send} = await editorFixture(t, {
    observer: {captureContent:false, onEvent: event => captured.push(event)},
    onEvent: event => { if (event.message?.method === 'libfx/hook') diagnosticHooks.push(event); },
    tools: { lookup: {description:'Find a match', inputSchema:{}, async execute(input, {observation}) {
      assert.deepEqual(observation.childObserve().parent, {rootSessionId:'fixture', sessionId:'fixture', turnId:'outer', callId:'lookup-1'});
      await observation.wait({kind:'question', prompt:'private'}, async () => ({outcome:'accepted', answers:['private']}));
      await observation.mcp({server:'docs', tool:'search', correlationId:'request-1'}, async () => ({isError:false}));
      return 'found';
    } } },
  });
  const turn = engine.prompt('search');
  const prompt = await next();
  const scope = {version:1, sessionId:'fixture', rootSessionId:'fixture', parentSessionId:null,
    turnId:'outer', executionId:'exec', stepIndex:1, contentCaptured:false, contentTruncated:false};
  send({method:'libfx/hook', params:{...scope, type:'tool.start', data:{call:{callId:'lookup-1', name:'lookup'}}}});
  send({method:'libfx/tool_call', id:99, params:{sessionId:'fixture', name:'lookup', toolCallId:'lookup-1', input:{}}});
  assert.equal((await next()).result.content, 'found');
  send({id:prompt.id, result:{stopReason:'end_turn'}});
  await turn.result;
  assert.deepEqual(captured.map(event => event.type), ['tool.start','wait.start','wait.end','mcp.start','mcp.request','mcp.end']);
  assert.equal(captured[4].data.requestId, 'request-1');
  assert.ok(captured.every(event => event.executionId === 'exec' && event.turnId === 'outer'));
  assert.ok(!JSON.stringify(captured).includes('private'));
  assert.deepEqual(diagnosticHooks, []);
});

async function interruptedLookupJournal(extraCalls = []) {
  const fixture = new URL('../../internal/session/testdata/journal-lookup.json', import.meta.url);
  const all = JSON.parse(await readFile(fixture, 'utf8'));
  const intent = all.findIndex(event => event.type === 'tool_intent');
  assert.ok(intent >= 0);
  for (const id of extraCalls) all[intent].data.push({...all[intent].data[0], id});
  return [Buffer.from(JSON.stringify({format:'libfx-journal-v1', events:all.slice(0, intent + 1)}))];
}

test('a recovered host tool reports the original call ID and its new execution', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-observe-rerun-'));
  t.after(() => rm(workspace, {recursive:true, force:true}));
  const events = [], calls = [];
  const engine = await createGxEngine({workspace, stateDir:join(workspace, 'state'),
    model:'fixture', apiKey:'fixture', baseURL:'offline://fixture/v1', nativeAddon:process.env.GX_NATIVE_ADDON,
    journalRecords:await interruptedLookupJournal(),
    observe:{onEvent:event => events.push(event)},
    tools:{lookup:{description:'lookup', inputSchema:{}, execute(input, context) {
      calls.push(context.observation.childObserve().parent);
      return 'recovered';
    }}},
  });
  try {
    const turn = engine.resume({onAmbiguous:() => 'rerun'});
    await assert.rejects(turn.result, /provider connection failed/);
    assert.equal(calls.length, 1);
    const start = events.find(event => event.type === 'turn.start');
    const tool = events.find(event => event.type === 'tool.start');
    assert.equal(start.turnId, 'open-two');
    assert.equal(start.data.resumed, true);
    assert.equal(tool.executionId, start.executionId);
    assert.equal(tool.turnId, start.turnId);
    assert.equal(tool.data.call.callId, 'saved-lookup');
    assert.equal(calls[0].callId, tool.data.call.callId);
    assert.equal(tool.data.rerun, true);
  } finally { await engine.close(); }
});

test('journal observers receive the store error and fence status before any model request', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-observer-fence-'));
  t.after(() => rm(workspace, {recursive:true, force:true}));
  for (const wrapped of [false, true]) {
    const events = [];
    const fence = new FxFencedError('new writer');
    const failure = wrapped ? new TypeError('store refused append', {cause:fence}) : fence;
    const engine = await createGxEngine({workspace, stateDir:join(workspace, 'state'), model:'fixture',
      apiKey:'fixture', nativeAddon:process.env.GX_NATIVE_ADDON, baseURL:'offline://fixture/v1',
      observe:{onEvent:event => events.push(event)},
      persistence:{load:async () => ({}), append:async () => {throw failure;}},
    });
    try {
      await assert.rejects(engine.prompt('fail the first append').result, {code:'FX_JOURNAL_APPEND_FAILED'});
      assert.deepEqual(events.filter(e => e.type === 'journal.error').map(e => e.data), [{error:failure.name, fenced:true}]);
      assert.ok(!events.some(e => e.type === 'journal.commit' || e.type === 'model.start'));
    } finally { await engine.close(); }
  }
});

test('cancelling parallel host tools ends each observation before the turn ends', {timeout:10000}, async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-observe-cancel-'));
  t.after(() => rm(workspace, {recursive:true, force:true}));
  const events = [], entered = Promise.withResolvers();
  let started = 0;
  const engine = await createGxEngine({workspace, stateDir:join(workspace, 'state'), model:'fixture',
    apiKey:'fixture', baseURL:'offline://fixture/v1', nativeAddon:process.env.GX_NATIVE_ADDON,
    journalRecords:await interruptedLookupJournal(['second-lookup']), observe:{captureContent:true, onEvent:event => events.push(event)},
    tools:{lookup:{description:'lookup', inputSchema:{}, writes:false, async execute(input, {signal}) {
      if (++started === 2) entered.resolve();
      await once(signal, 'abort');
      return 'late reply';
    }}},
  });
  try {
    const turn = engine.resume({onAmbiguous:() => 'rerun'});
    await entered.promise;
    turn.cancel();
    assert.equal((await turn.result).stopReason, 'cancelled');
    const ends = events.filter(event => event.type === 'tool.end');
    assert.deepEqual(ends.map(event => event.data.call.callId), ['saved-lookup', 'second-lookup']);
    for (const end of ends) {
      assert.equal(end.data.status, 'cancelled');
      assert.equal(end.data.error, 'Cancelled');
      assert.equal(end.data.output, null);
      assert.ok(events.indexOf(end) < events.findIndex(event => event.type === 'turn.end'));
    }
    assert.ok(!events.some(event => event.type === 'tool.result'));
  } finally { await engine.close(); }
});

test('a rich tool result retains source references when ACP escaping exceeds its frame', async t => {
  const pixels = Buffer.alloc(3072);
  Buffer.from('89504e470d0a1a0a', 'hex').copy(pixels);
  let images, text;
  const {engine, next, send} = await editorFixture(t, {tools:{
    load_image:{description:'load image', inputSchema:{}, execute() {
      return {type:'libfx.tool-result', text, images};
    }},
  }});
  for (const referenced of [true, false]) {
    images = [{type:'image', mimeType:'image/png', data:pixels.toString('base64'),
      ...(referenced && {sourceRef:'host:outer-frame'})}];
    text = 'x'.repeat(8 * 1024 * 1024 - Buffer.byteLength(JSON.stringify({text:'', images})) - 32);
    const turn = engine.prompt('load');
    const prompt = await next();
    send({method:'libfx/tool_call', id:99, params:{sessionId:'fixture', name:'load_image', toolCallId:'img', input:{}}});
    const {result} = await next();
    if (referenced) {
      assert.equal(result.isError, false);
      const content = JSON.parse(result.content);
      assert.equal(content.text.length, text.length);
      assert.deepEqual(content.images, [{type:'image', mimeType:'image/png', sourceRef:'host:outer-frame'}]);
    } else assert.deepEqual(result, {content:'Host tool result exceeded the response frame limit', isError:true});
    send({id:prompt.id, result:{stopReason:'end_turn'}});
    await turn.result;
  }
});

test('rich result limits distinguish image bytes from JSON overhead', async t => {
  let value;
  const {engine, next, send} = await editorFixture(t, {tools:{
    load_image:{description:'load image', inputSchema:{}, execute:() => value},
  }});
  const image = (length, sourceRef) => {
    const bytes = Buffer.alloc(length * 3 / 4);
    Buffer.from('89504e470d0a1a0a', 'hex').copy(bytes);
    return {type:'image', mimeType:'image/png', data:bytes.toString('base64'), ...(sourceRef && {sourceRef})};
  };
  const mib = 1024 * 1024;
  for (const [size, count, reason] of [
    [5*mib+4, 1, 'invalid tool image'],
    [4.25*mib, 2, 'tool images exceed the result limit'],
    [4*mib, 2, 'typed tool result exceeds the result limit'],
  ]) {
    for (const referenced of [false, true]) {
      const images = Array.from({length:count}, (_,i) => image(size, referenced && 'host:'+i));
      value = {type:'libfx.tool-result', text:'images', images};
      const turn = engine.prompt('load');
      const prompt = await next();
      send({method:'libfx/tool_call', id:99, params:{sessionId:'fixture', name:'load_image', toolCallId:'img', input:{}}});
      const {result} = await next();
      if (referenced) {
        assert.equal(result.isError, false);
        assert.deepEqual(JSON.parse(result.content).images, images.map(({data, ...metadata}) => metadata));
      } else assert.deepEqual(result, {content:reason, isError:true});
      send({id:prompt.id, result:{stopReason:'end_turn'}});
      await turn.result;
    }
  }
});

test('journal.open describes the checkpoint and uncovered events after successful restore', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-journal-open-'));
  t.after(() => rm(workspace, {recursive: true, force: true}));
  const fixtures = new URL('../../internal/session/testdata/', import.meta.url);
  const snapshot = await readFile(new URL('journal-closed-one.fxsn', fixtures));
  const lookup = JSON.parse(await readFile(new URL('journal-lookup.json', fixtures)));
  for (const [checkpoint, count, expectedEvents, turns, resumable] of [
    [false, 0, 0, 0, false],
    [false, 4, 4, 1, false],
    [true, 4, 0, 1, false],
    [true, 7, 3, 1, true],
  ]) {
    const opens = [];
    const persistence = {
      async load() {
        const data = Buffer.from(JSON.stringify({format: 'libfx-journal-v1', events: lookup.slice(0, count)}));
        return {checkpoint: checkpoint ? {through: 'snap', data: snapshot} : null, journal: [{cursor: 'tail', data}]};
      },
      append() { assert.fail('opening the journal wrote to it'); },
    };
    const engine = await createGxEngine({nativeAddon: process.env.GX_NATIVE_ADDON, workspace,
      stateDir: join(workspace, 'profile'), model: 'fixture', apiKey: 'fixture', persistence,
      onEvent({type, timestamp, ...detail}) {
        if (type === 'journal.open') opens.push(detail);
      },
    });
    try {
      assert.deepEqual(opens, [{events: expectedEvents, checkpoint, turns, resumable}]);
    } finally { await engine.close(); }
  }
});

test('native lifecycle events bracket the ACP session through concurrent closes', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-runtime-exit-'));
  t.after(() => rm(workspace, {recursive: true, force: true}));
  const trace = [];
  const engine = await createGxEngine({nativeAddon: process.env.GX_NATIVE_ADDON,
    workspace, stateDir: join(workspace, 'profile'), model: 'fixture', apiKey: 'fixture',
    onEvent(event) {
      if (event.type.startsWith('runtime.')) trace.push([event.type, event.code]);
      else if (event.type === 'acp.send') trace.push(event.message.method);
    },
  });
  await Promise.all([engine.close(), engine.close()]);
  assert.deepEqual(trace, [['runtime.start', undefined], ['runtime.ready', undefined],
    'initialize', 'session/new', ['runtime.exit', 0]]);
});

test('core exit during image preparation fails the turn, iterator and queued steer', {timeout: 5000}, async t => {
  const exits = [];
  const controller = new AbortController();
  const {engine, responses} = await editorFixture(t, {
    onEvent(event) {
      if (event.type === 'runtime.exit') {
        exits.push(event.code);
        controller.abort();
      }
    },
  });
  const reading = Promise.withResolvers();
  class SlowBlob extends Blob {
    arrayBuffer() {
      reading.resolve();
      return new Promise(() => {});
    }
  }
  const turn = engine.prompt([{type: 'image', data: new SlowBlob(['pixels'], {type: 'image/png'})}], {signal: controller.signal});
  await reading.promise;
  const expected = /gx core closed its output/;
  const settled = Promise.all([
    assert.rejects(turn.result, expected),
    assert.rejects(turn[Symbol.asyncIterator]().next(), expected),
    assert.rejects(turn.steer('hold'), expected),
  ]);
  responses.end();
  await settled;
  await engine.close();
  assert.deepEqual(exits, [1]);
});

test('closing during a prompt drains the cancellation journal before ending the core', {timeout: 5000}, async t => {
  const requests = new PassThrough();
  const responses = new PassThrough();
  const frames = createInterface({input: requests})[Symbol.asyncIterator]();
  requests.on('end', () => responses.end());
  t.after(() => { requests.destroy(); responses.destroy(); });
  const next = async () => JSON.parse((await frames.next()).value);
  const send = frame => responses.write(JSON.stringify({jsonrpc: '2.0', ...frame}) + '\n');
  const store = createMemoryPersistence();
  const saving = Promise.withResolvers();
  const release = Promise.withResolvers();
  const opening = connectEngine(Duplex.from({writable: requests, readable: responses}), {
    workspace: process.cwd(), checkpointAfterBytes: 0,
    persistence: {...store, async saveCheckpoint(input) {
      saving.resolve();
      await release.promise;
      await store.saveCheckpoint(input);
    }},
  });
  send({id: (await next()).id, result: {agentCapabilities: {_meta: {fx: {journalWriter: true}}}}});
  send({id: (await next()).id, result: {sessionId: 'close-test'}});
  const engine = await opening;
  const turn = engine.prompt('Wait for cancellation.');
  const prompt = await next();
  const closing = engine.close();
  assert.equal((await next()).method, 'session/cancel');
  assert.throws(() => engine.prompt('another turn'), /closed/);
  send({id: 'commit', method: 'libgx/journal_append', params: {
    sessionId: engine.sessionId, type: 'turn_committed', data: {}, barrier: true,
  }});
  assert.equal((await next()).result, true);
  send({id: prompt.id, result: {stopReason: 'cancelled'}});
  assert.equal((await turn.result).stopReason, 'cancelled');
  const capture = await next();
  assert.equal(capture.method, 'libfx/snapshot');
  send({id: capture.id, result: {snapshot: 'AQI='}});
  await saving.promise;
  assert.equal(requests.writableEnded, false);
  release.resolve();
  await closing;
  assert.deepEqual([...store.checkpoint.data], [1, 2]);
});

test('checkpoint calls from a send observer wait for their predecessor', async t => {
  const nested = [];
  let engine;
  const fixture = await editorFixture(t, {onEvent(event) {
    if (event.type === 'acp.send' && event.message.method === 'libfx/checkpoint' && nested.length < 4) {
      nested.push(engine.checkpoint());
    }
  }});
  engine = fixture.engine;
  const first = engine.checkpoint();
  for (let index = 0; index < 5; index++) {
    const frame = await fixture.next();
    assert.equal(frame.method, 'libfx/checkpoint');
    assert.equal(nested.length, Math.min(index + 1, 4));
    fixture.send({id: frame.id, result: {checkpoint: 'AQI='}});
  }
  for (const bytes of await Promise.all([first, ...nested])) assert.deepEqual([...bytes], [1, 2]);
});

test('a queued checkpoint rechecks whether a prompt is running', async t => {
  const {engine, next, send} = await editorFixture(t);
  const first = engine.checkpoint();
  const queued = engine.checkpoint();
  const turn = engine.prompt('Continue');
  const capture = await next();
  const prompt = await next();
  assert.equal(capture.method, 'libfx/checkpoint');
  assert.equal(prompt.method, 'session/prompt');
  send({id: capture.id, result: {checkpoint: 'AQI='}});
  assert.deepEqual([...(await first)], [1, 2]);
  await assert.rejects(queued, /cannot checkpoint while a prompt is active/);
  send({id: prompt.id, result: {stopReason: 'end_turn'}});
  await turn.result;
  const later = engine.checkpoint();
  send({id: (await next()).id, result: {checkpoint: 'AwQ='}});
  assert.deepEqual([...(await later)], [3, 4]);
});

test('prompt image errors identify the offending block and distinguish byte and frame limits', async t => {
  const {engine, next, send} = await editorFixture(t);
  const image = data => ({type: 'image', mimeType: 'image/png', data});
  const text = {type: 'text', text: 'Inspect'};
  const jpeg = Buffer.from([255, 216, 255, 224]);
  for (const data of [jpeg, jpeg.toString('base64')]) {
    assert.throws(() => engine.prompt([text, image(data)]), /block 1 holds image\/jpeg data, not image\/png/);
  }
  assert.throws(() => engine.prompt([image('aGVsbG9=')]), /requires canonical base64 data/);
  assert.throws(() => engine.prompt([image('')]), /requires base64 data, bytes, or a Blob/);
  assert.throws(() => engine.prompt([{type: 'image', sourceRef: 'host:photo'}]), /requires a mimeType/);
  assert.throws(() => engine.prompt([image(Buffer.alloc(8))]), /not a PNG, JPEG, GIF or WebP/);
  const large = new Blob([Buffer.alloc(3.5 * 1024 * 1024)], {type: 'image/png'});
  assert.throws(() => engine.prompt([image(large), image(large)]), /prompt images exceed the 6291456 byte/);
  const boundary = new Blob([Buffer.alloc(3 * 1024 * 1024)], {type: 'image/png'});
  assert.throws(() => engine.prompt([image(boundary), image(boundary)]), /frame limit/);
  const turn = engine.prompt([image(large), image(large)].map((block, i) => ({...block, sourceRef: 'host:' + i})));
  const prompt = await next();
  assert.deepEqual(prompt.params.prompt, [0, 1].map(i => ({type: 'image', mimeType: 'image/png', sourceRef: 'host:' + i})));
  send({id: prompt.id, result: {stopReason: 'end_turn'}});
  await turn.result;
});

test('a Blob reader can return a sliced byte view while a steer waits for submission', async t => {
  const {engine, next, send} = await editorFixture(t);
  const read = Promise.withResolvers();
  class DeferredBlob extends Blob {
    arrayBuffer() { return read.promise; }
  }
  const pixels = Buffer.from('0089504e470d0a1a0a00', 'hex').subarray(1, 9);
  const turn = engine.prompt([{type: 'image', data: new DeferredBlob(['pixels'], {type: 'image/png'})}]);
  const steer = turn.steer('Inspect the image');
  read.resolve(pixels);
  const prompt = await next();
  assert.equal(prompt.method, 'session/prompt');
  assert.equal(prompt.params.prompt[0].data, pixels.toString('base64'));
  const steering = await next();
  assert.equal(steering.method, 'libfx/steer');
  send({id: steering.id, result: {id: steer.id}});
  await steer;
  send({id: prompt.id, result: {stopReason: 'end_turn'}});
  await turn.result;
});

test('a Blob from another window can return its own realm’s ArrayBuffer', async t => {
  const {engine, next, send} = await editorFixture(t);
  const pixels = runInNewContext('Uint8Array.of(255, 216, 255).buffer');
  assert.equal(pixels instanceof ArrayBuffer, false);
  class WindowBlob extends Blob {
    async arrayBuffer() { return pixels; }
  }
  const turn = engine.prompt([{type:'image', data:new WindowBlob(['jpg'], {type:'image/jpeg'})}]);
  const prompt = await Promise.race([next(), turn.result]);
  assert.equal(prompt.params.prompt[0].data, '/9j/');
  send({id:prompt.id, result:{stopReason:'end_turn'}});
  await turn.result;
});

test('a failed prompt write rejects queued steering without sending it', async t => {
  const methods = [];
  const {engine, stream} = await editorFixture(t, {
    onEvent(event) {
      if (event.type === 'acp.send') methods.push(event.message.method);
    },
  });
  const failure = new Error('prompt write failed');
  stream.write = () => { throw failure; };
  const png = Buffer.from('89504e470d0a1a0a', 'hex');
  const turn = engine.prompt([{type: 'image', data: new Blob([png], {type: 'image/png'})}]);
  const steer = turn.steer('Inspect the image');
  await Promise.all([turn.result, steer].map(pending => assert.rejects(pending, error => error === failure)));
  assert.deepEqual(methods.slice(2), ['session/prompt']);
});

test('withdraw reaches the core while steering acceptance is pending', {timeout: 5000}, async t => {
  const {engine, next, send} = await editorFixture(t);
  const turn = engine.prompt('Start');
  const prompt = await next();
  const steer = turn.steer('Change direction');
  const offered = await next();
  const withdrawn = turn.withdraw(steer.id);
  const withdrawal = await next();
  assert.equal(withdrawal.method, 'libfx/withdraw');
  assert.equal(withdrawal.params.id, steer.id);
  send({id: withdrawal.id, result: {result: 'withdrawn'}});
  assert.equal(await withdrawn, 'withdrawn');
  send({id: offered.id, result: {id: steer.id}});
  assert.deepEqual(await steer, {id: steer.id});
  send({id: prompt.id, result: {stopReason: 'end_turn'}});
  await turn.result;
});

test('steering queued during image preparation enforces count and UTF-8 byte limits', async t => {
  const {engine} = await editorFixture(t);
  class HeldBlob extends Blob {
    arrayBuffer() { return new Promise(() => {}); }
  }
  for (const [text, count] of [['x', 64], ['é'.repeat(32768), 16]]) {
    const turn = engine.prompt([{type: 'image', data: new HeldBlob(['pixels'], {type: 'image/png'})}]);
    const pending = Array.from({length: count}, () => assert.rejects(turn.steer(text), /no prompt is running/));
    await assert.rejects(turn.steer(text), /steering queue is full/);
    turn.cancel();
    await Promise.all(pending);
    assert.equal((await turn.result).stopReason, 'cancelled');
  }
});

test('failed host tools preserve rich errors and provide text for empty failures', async t => {
  let failure;
  const {engine, next, send} = await editorFixture(t, {tools: {
    probe: {description: 'Probe', inputSchema: {}, execute() { throw failure; }},
  }});
  const turn = engine.prompt('probe');
  const prompt = await next();
  const rich = {type: 'libfx.tool-result', text: '', images: []};
  for (const [name, thrown, expected] of [
    ['probe', new Error(''), {content: 'Tool probe failed without a message'}],
    ['probe', {toString: () => 'host failure', message: 'ignored'}, {content: 'host failure'}],
    ['probe', Object.assign(new Error(''), {toolResult: rich}), {content: '{"text":"","images":[]}', contentType: 'rich'}],
    ['probe', Object.assign(new Error('original failure'), {toolResult: {...rich, images: null}}), {content: 'original failure'}],
    ['missing', null, {content: 'unknown host tool: missing'}],
  ]) {
    failure = thrown;
    send({id: 98, method: 'libfx/tool_call', params: {sessionId: engine.sessionId, toolCallId: 'call', name, input: {}}});
    assert.deepEqual((await next()).result, {...expected, isError: true});
  }
  send({id: prompt.id, result: {stopReason: 'end_turn'}});
  await turn.result;
});

test('host tool registration identifies invalid schemas and ignores host flags on provider tools', async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-tool-registration-'));
  t.after(() => rm(workspace, {recursive: true, force: true}));
  const options = {nativeAddon: process.env.GX_NATIVE_ADDON, workspace, stateDir: join(workspace, 'state'),
    apiKey: 'fixture', model: 'fixture'};
  const circular = {};
  circular.properties = circular;
  for (const inputSchema of [circular, {value: 1n}]) {
    await assert.rejects(createGxEngine({...options, tools: {
      lookup: {description: 'Lookup', inputSchema, execute() {}},
    }}), {name: 'TypeError', message: 'tool lookup inputSchema must be JSON-serializable'});
  }
  await assert.rejects(createGxEngine({...options, tools: Array(1)}), /tool 0 must be an object/);
  const engine = await createGxEngine({...options, tools: {
    web_search: {providerExecuted: true, writes: 'unused', idempotent: null},
  }});
  await engine.close();
});

// Port fx/sdk/tests/test-agent-step-limit.mjs through the native host transport.
test('host fetch streams a turn beyond 64 tool steps', { timeout: 30000 }, async t => {
  const workspace = await mkdtemp(join(tmpdir(), 'gx-host-steps-'));
  t.after(() => rm(workspace, { recursive: true, force: true }));
  const requests = [];
  const executed = [];
  const engine = await createGxEngine({
    workspace, stateDir: join(workspace, 'state'), backend: 'native', nativeAddon: process.env.GX_NATIVE_ADDON,
    model: 'fixture', apiKey: 'fixture', baseURL: 'https://fixture.invalid/v1',
    confirm: () => true, readCheckpointImage: () => null,
    tools: { tick: {
      description: 'Record a step', inputSchema: { type: 'object', properties: { index: { type: 'integer' } } },
      execute({ index }) { executed.push(index); return 'step ' + index; },
    } },
    fetch(url, init) {
      if (init.method === 'GET') return Response.json({ data: [{ id: 'fixture' }] });
      requests.push({url, auth: init.headers.get('authorization'), model: JSON.parse(init.body).model});
      const index = requests.length;
      const done = index > 65;
      const delta = done ? { content: 'finished' } : {
        tool_calls: [{ index: 0, id: 'step-' + index, type: 'function',
          function: { name: 'tick', arguments: JSON.stringify({ index }) } }],
      };
      const frame = { choices: [{ delta, finish_reason: done ? 'stop' : 'tool_calls' }] };
      return new Response('data: ' + JSON.stringify(frame) + '\n\ndata: [DONE]\n\n',
        { headers: { 'content-type': 'text/event-stream' } });
    },
  });
  try {
    const turn = engine.prompt('Run 65 steps.');
    const events = [];
    for await (const event of turn) events.push(event);
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.equal(requests.length, 66);
    assert.deepEqual(requests[0], {url:'https://fixture.invalid/v1/chat/completions', auth:'Bearer fixture', model:'fixture'});
    assert.deepEqual(executed, Array.from({length:65}, (_, i) => i + 1));
    assert.equal(events.filter(e => e.type === 'tool_end').length, 65);
    assert.equal(events.filter(e => e.type === 'text_delta').map(e => e.delta).join(''), 'finished');
  } finally { await engine.close(); }
});

for (const stage of ['headers', 'body']) {
  test('native fetch aborts while waiting for ' + stage, {timeout: 10000}, async t => {
    const workspace = await mkdtemp(join(tmpdir(), 'gx-host-abort-'));
    t.after(() => rm(workspace, { recursive: true, force: true }));
    let ready, aborted;
    const started = new Promise(resolve => { ready = resolve; });
    const stopped = new Promise(resolve => { aborted = resolve; });
    const engine = await createGxEngine({
      workspace, stateDir:join(workspace,'state'), model:'fixture', apiKey:'fixture',
      backend:'native', nativeAddon:process.env.GX_NATIVE_ADDON, baseURL:'https://fixture.invalid/v1',
      fetch(url, init) {
        if (init.method === 'GET') return Response.json({data:[{id:'fixture'}]});
        init.signal.addEventListener('abort', aborted, {once:true});
        if (stage === 'headers') {
          ready();
          return new Promise(() => {});
        }
        return new Response(new ReadableStream({pull() { ready(); }}), {headers:{'content-type':'text/event-stream'}});
      },
    });
    try {
      const turn = engine.prompt('wait');
      await started;
      turn.cancel();
      assert.equal((await turn.result).stopReason, 'cancelled');
      await stopped;
    } finally { await engine.close(); }
  });
}

test('native Codex host refreshes a durable session and retries a cut reply', {timeout:15000}, async t => {
  const {checkCodexHost} = await import('../testdata/codex-host.mjs');
  const workspace = await mkdtemp(join(tmpdir(), 'gx-codex-host-'));
  t.after(() => rm(workspace, {recursive:true, force:true}));
  await checkCodexHost({workspace, stateDir:join(workspace,'state'), backend:'native', nativeAddon:process.env.GX_NATIVE_ADDON});
});

for (const [provider, checkHost] of [
  ['gateway', (await import('../testdata/gateway-host.mjs')).checkGatewayHost],
  ['google', (await import('../testdata/google-host.mjs')).checkGoogleHost],
  ['grok', (await import('../testdata/grok-host.mjs')).checkGrokHost],
  ['custom', (await import('../testdata/custom-host.mjs')).checkCustomHost],
]) {
  test('native host credentials and session recovery for ' + provider, {timeout:30000}, async t => {
    const workspace = await mkdtemp(join(tmpdir(), 'gx-' + provider + '-host-'));
    t.after(() => rm(workspace, {recursive:true, force:true}));
    await checkHost({workspace, stateDir:join(workspace,'state'), backend:'native', nativeAddon:process.env.GX_NATIVE_ADDON});
  });
}
