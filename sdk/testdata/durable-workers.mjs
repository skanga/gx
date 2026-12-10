import assert from 'node:assert/strict';
import { createGxAgent, memory } from '../node.mjs';

const [workspace, nativeAddon] = process.argv.slice(2);
const options = { workspace, stateDir: workspace, nativeAddon, durability: memory(), handOffOnSigterm: false };
let toolCalls = 0;
options.tools = { remember: {
  description: 'Record a marker', inputSchema: { type: 'object' }, idempotent: false,
  execute(input, context) {
    assert.equal(context.sessionId, 'portable');
    toolCalls++;
    return 'Stored marker.';
  },
} };
options.confirm = request => request.sessionId === 'portable';
const first = createGxAgent(options);
const sessionId = 'portable';
try {
  const turn = first.session(sessionId).prompt('First durable prompt.', {messageId: 'first'});
  let text = '';
  for await (const event of turn) if (event.type === 'text_delta') text += event.delta;
  assert.equal(text, 'Recorded.');
  assert.equal(toolCalls, 1);
  assert.equal((await turn.result).stopReason, 'end_turn');
} finally { await first.close(); }

const second = createGxAgent(options);
try {
  const session = second.session(sessionId);
  assert.equal((await session.prompt('First durable prompt.', {messageId: 'first'}).result).repeated, true);
  assert.equal((await session.prompt('Remember my earlier turn.', {messageId: 'second'}).result).stopReason, 'end_turn');
  assert.equal(Buffer.from(await session.checkpoint()).subarray(0, 4).toString(), 'FXCP');
} finally { await second.close(); }
