import assert from 'node:assert/strict';
import { Socket } from 'node:net';
import { Duplex } from 'node:stream';
import { connectEngine } from '../node-engine.mjs';

const [workspace, sessionId] = process.argv.slice(2);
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
  const turn = engine.prompt(sessionId ? 'Recall the note.' : 'Read note.txt.');
  const events = [];
  for await (const event of turn) events.push(event);
  const result = await turn.result;
  assert.equal(result.stopReason, 'end_turn');
  assert.equal(events.filter(e => e.type === 'text_delta').map(e => e.delta).join(''), 'Checked.');
  if (!sessionId) {
    assert.equal(approvals, 1);
    assert.ok(events.some(e => e.type === 'tool_end' && e.content.includes('content from file')));
    const wait = engine.prompt('Read note.txt again and wait for confirmation.');
    for await (const e of wait) {
      if (e.type === 'tool_start') { wait.cancel(); break; }
    }
    assert.equal((await wait.result).stopReason, 'cancelled');
  }
  console.log(engine.sessionId);
} finally {
  await engine.close();
}
