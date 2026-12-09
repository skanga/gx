import assert from 'node:assert/strict';
import { once } from 'node:events';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { openCore, createGxEngine } from '../node.mjs';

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
