import assert from 'node:assert/strict';
import { Socket } from 'node:net';
import { Duplex } from 'node:stream';
import { connectEngine } from '../node-engine.mjs';

const [workspace, sessionId, scenario] = process.argv.slice(2);
const readable = new Socket({ fd: 3, readable: true, writable: false });
const writable = new Socket({ fd: 4, readable: false, writable: true });
writable.once('finish', () => writable.destroy());
let approvals = 0;
const engine = await connectEngine(Duplex.from({ readable, writable }), {
  workspace, sessionId, confirm: ({ toolCall }) => {
    assert.equal(toolCall.title.includes('read_file'), true);
    approvals++;
    return true;
  },
});
try {
  const turn = sessionId ? engine.resume() : engine.prompt('Read note.txt.');
  assert.ok(turn);
  if (sessionId) assert.equal(turn.id, scenario === 'crash' ? null : 'transfer-1');
  const events = [];
  for await (const event of turn) events.push(event);
  const result = await turn.result;
  assert.equal(result.stopReason, 'end_turn');
  assert.equal(events.filter(e => e.type === 'text_delta').map(e => e.delta).join(''), 'Checked.');
  assert.equal(engine.resume(), null);
  if (sessionId) assert.equal(approvals, 0);
  if (!sessionId) {
    assert.equal(approvals, 1);
    assert.ok(events.some(e => e.type === 'tool_end' && e.content.includes('content from file')));
    const wait = engine.prompt('Read note.txt again and report.', { turnId: 'transfer-1' });
    assert.throws(() => engine.resume(), /active turn/);
    for await (const e of wait) {
      if (e.type === 'tool_end') { wait.cancel({ reason: 'handoff' }); break; }
    }
    assert.equal((await wait.result).stopReason, 'cancelled');
    assert.throws(() => engine.resume(), /handed off/);
  }
  console.log(engine.sessionId);
} finally {
  await engine.close();
}
