import assert from 'node:assert/strict';
import { readFile, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { Socket } from 'node:net';
import { Duplex } from 'node:stream';
import { connectEngine } from '../node-engine.mjs';

const [workspace, sessionId, scenario] = process.argv.slice(2);
const readable = new Socket({ fd: 3, readable: true, writable: false });
const writable = new Socket({ fd: 4, readable: false, writable: true });
writable.once('finish', () => writable.destroy());
let approvals = 0, turn;
const engine = await connectEngine(Duplex.from({ readable, writable }), {
  workspace, sessionId, checkpoint: scenario === 'restore' ? await readFile(join(workspace, 'saved.fxcp')) : undefined, confirm: async ({ toolCall }) => {
    assert.equal(toolCall.title.includes('read_file'), true);
    approvals++;
    if (scenario === 'yield' && !sessionId) {
      const a = turn.yield();
      assert.equal(turn.yield(), a);
      await a;
      return true;
    }
    if (approvals === 1 && !sessionId && scenario === 'handoff') {
      const retained = turn.steer([{ type: 'text', text: 'Guidance to retain.' }], 'steer-1');
      const removed = turn.steer('Guidance to withdraw.');
      await assert.rejects(turn.steer('é'.repeat(32769)), /65536 bytes/);
      assert.equal(await turn.withdraw('unknown'), 'already_placed');
      assert.equal(retained.id, 'steer-1');
      assert.deepEqual(await retained, { id: retained.id });
      assert.deepEqual(await removed, { id: removed.id });
      assert.equal(await turn.withdraw(removed.id), 'withdrawn');
    }
    return true;
  },
});
async function testYield() {
  assert.throws(() => engine.prompt('invalid', {yieldAt: -1}), /yieldAt/);
  turn = sessionId ? engine.resume({ yieldAt: 1 }) : engine.prompt('Read note twice.', {turnId: 'yield-turn'});
  assert.equal(turn.id, 'yield-turn');
  assert.equal((await turn.result).stopReason, 'yielded');
  assert.equal(approvals, 1);
  if (sessionId) {
    turn = engine.resume({ yieldAt: 1 });
    assert.equal(turn.id, 'yield-turn');
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.equal(engine.resume(), null);
    assert.equal(approvals, 1);
  }
}

async function testConversation() {
  turn = sessionId ? engine.resume() : engine.prompt('Read note.txt.');
  assert.ok(turn);
  if (sessionId) assert.equal(turn.id, scenario === 'crash' ? null : 'transfer-1');
  const events = [];
  for await (const event of turn) events.push(event);
  const result = await turn.result;
  assert.equal(result.stopReason, 'end_turn');
  assert.equal(events.filter(e => e.type === 'text_delta').map(e => e.delta).join(''), 'Checked.');
  if (sessionId && scenario === 'handoff') {
    assert.deepEqual(events.filter(e => e.type === 'user_message'), [{ type: 'user_message', id: 'saved-steer', text: 'Guidance across handoff.' }]);
    await assert.rejects(engine.followUp([{ type: 'image' }]), /text blocks/);
    await assert.rejects(engine.followUp('é'.repeat(32769)).accepted, /65536 bytes/);
    const ids = JSON.parse(await readFile(join(workspace, 'follow-ups.json'), 'utf8'));
    const first = engine.followUp('live first');
    const second = engine.followUp([{ type: 'text', text: 'live second' }]);
    for (const entry of [first, second]) {
      assert.deepEqual(await entry.accepted, { id: entry.id });
      const turn = await entry;
      assert.equal(turn.id, entry.id);
      assert.equal((await turn.result).stopReason, 'end_turn');
    }
    for (const id of ids) {
      const queued = engine.resume();
      assert.equal(queued.id, id);
      assert.equal((await queued.result).stopReason, 'end_turn');
    }
  }
  assert.equal(engine.resume(), null);
  if (sessionId) assert.equal(approvals, 0);
  if (!sessionId) {
    assert.equal(approvals, 1);
    assert.deepEqual(events.filter(e => e.type === 'user_message'), [{ type: 'user_message', id: 'steer-1', text: 'Guidance to retain.' }]);
    assert.equal(await turn.withdraw('steer-1'), 'already_placed');
    assert.ok(events.some(e => e.type === 'tool_end' && e.content.includes('content from file')));
    const wait = engine.prompt('Read note.txt again and report.', { turnId: 'transfer-1' });
    assert.throws(() => engine.resume(), /active turn/);
    for await (const e of wait) {
      if (e.type === 'text_delta' && e.delta === 'Waiting.') {
        await wait.steer('Guidance across handoff.', 'saved-steer');
        const pending = ['stored first', 'stored second'].map(text => engine.followUp(text));
        const accepted = await Promise.all(pending.map(entry => entry.accepted));
        await writeFile(join(workspace, 'follow-ups.json'), JSON.stringify(accepted.map(item => item.id)));
        wait.cancel({ reason: 'handoff' });
        for (const entry of pending) await assert.rejects(entry, /handed off/);
        break;
      }
    }
    assert.equal((await wait.result).stopReason, 'cancelled');
    assert.throws(() => engine.resume(), /handed off/);
  }
}
try {
  if (scenario === 'checkpoint' || scenario === 'restore') {
    const image = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=';
    const input = scenario === 'restore' ? 'Recall the image.' : [{ type: 'text', text: 'Remember this image.' }, { type: 'image', mimeType: 'image/png', data: image }];
    turn = engine.prompt(input);
    await assert.rejects(engine.checkpoint(), /active turn/);
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.equal(approvals, scenario === 'restore' ? 0 : 1);
    const saved = await engine.checkpoint();
    assert.ok(saved instanceof Uint8Array);
    assert.equal(Buffer.from(saved.subarray(0, 4)).toString(), 'FXCP');
    if (scenario === 'checkpoint') await writeFile(join(workspace, 'saved.fxcp'), saved);
  } else if (scenario === 'yield') await testYield();
  else await testConversation();
  console.log(engine.sessionId);
} finally {
  await engine.close();
}
