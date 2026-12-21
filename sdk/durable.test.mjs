import assert from 'node:assert/strict';
import test from 'node:test';
import { local } from './durable/local.mjs';
import { vercel } from './durable/vercel.mjs';
import { world } from './durable/world.mjs';
import { memory, wakeHandler } from './node.mjs';
import { createDurableAgentFactory } from './durable.mjs';

test('workers sharing memory deduplicate a delivered prompt and replay its output', async () => {
  const storage = memory();
  const encoder = new TextEncoder();
  let turns = 0;
  const createAgent = createDurableAgentFactory({
    defaultDurability: () => storage,
    harness: () => ({
      async open({ store }) {
        const loaded = await store.load();
        const records = loaded.journal.map(record => record.data);
        return {
          openTurn: null,
          prompt(input, { turnId }) {
            turns++;
            const data = encoder.encode(input);
            const result = (async () => {
              await store.append({ idempotencyKey: turnId + ':start', data, marks: [{ start: turnId }] });
              await store.append({ idempotencyKey: turnId + ':end', data, marks: [{ end: true }] });
              records.push(data);
              return { stopReason: 'end_turn' };
            })();
            return {
              result, async steer() {}, cancel() {},
              async *[Symbol.asyncIterator]() { await result; yield { type: 'text_delta', delta: input }; },
            };
          },
          async settled() {}, async saveCheckpoint() {}, async close() {},
          async exportCheckpoint() { return records.at(-1); },
        };
      },
    }),
  });

  const first = createAgent({ durability: storage });
  const second = createAgent({ durability: storage });
  try {
    const writer = first.session('shared');
    const reader = second.session('shared');
    const turn = writer.prompt('one message', { messageId: 'msg-1' });
    const events = [];
    for await (const event of turn) events.push(event);
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.equal(events.filter(e => e.type === 'text_delta').map(e => e.delta).join(''), 'one message');
    const retry = reader.prompt('one message', { messageId: 'msg-1' });
    assert.equal((await retry.result).repeated, true);
    assert.equal(turns, 1);
    const stream = reader.stream(0).getReader();
    const lines = [];
    try {
      while (!lines.some(line => line.type === 'turn_end')) {
        const { value } = await stream.read();
        lines.push(...new TextDecoder().decode(value).trim().split('\n').map(line => JSON.parse(line)));
      }
    } finally {
      await stream.cancel();
    }
    assert.deepEqual(lines.map(line => line.type), ['turn_start', 'text_delta', 'turn_end']);
    assert.equal(new TextDecoder().decode(await reader.checkpoint()), 'one message');
    await assert.rejects(reader.steer('again', {messageId:'msg-1'}), {code:'FX_MESSAGE_ID_IN_USE'});
    await assert.rejects(reader.steer('bad', {messageId:'no spaces'}), TypeError);
    await writer.steer('guide me', {messageId:'guide'});
    await reader.steer('guide me', {messageId:'guide'});
    const after = reader.prompt('after the guide', {messageId:'after'});
    assert.equal((await after.result).stopReason, 'end_turn');
    assert.equal(turns, 3, 'a steer retried on a second worker must run only once');
  } finally {
    await Promise.all([first.close(), second.close()]);
  }
});

test('in-process storage validates deadlines and has no HTTP queue route', async () => {
  assert.throws(() => memory({ maxDurationMs: 2 ** 31 }), TypeError);
  assert.throws(() => memory({ reserveMs: -1 }), TypeError);
  assert.equal((await wakeHandler()(new Request('https://example.invalid/wake'))).status, 503);
});

test('Workflow adapters configure lease ownership before opening their stores', () => {
  const localStore = local({ dir: '.' });
  assert.equal(localStore.alive(localStore.holderInfo()), true);
  assert.equal(localStore.queueDurable, false);
  assert.equal(vercel().runInRequest, true);
  assert.equal(vercel({ leaseMs: 1500 }).runInRequest, false);
  const supplied = {};
  const wrapped = world(supplied, { store: 'tenant' });
  assert.equal(wrapped.world(), supplied);
  assert.equal(wrapped.owned, false);
  assert.throws(() => world(supplied, { runInRequest: true }), /needs queueLeases/);
});
