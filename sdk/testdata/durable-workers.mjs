import assert from 'node:assert/strict';
import { createGxAgent, memory } from '../node.mjs';

const [workspace, nativeAddon, mode] = process.argv.slice(2);
const options = { workspace, stateDir: workspace, nativeAddon, durability: memory(), handOffOnSigterm: false };
const toolStarted = Promise.withResolvers();
const releaseTool = Promise.withResolvers();
const yieldRequested = Promise.withResolvers();
const resumedCrashes = [];
options.onEvent = event => {
  if (event.type === 'acp.receive' && event.message.params?.type === 'turn_resumed') resumedCrashes.push(event.message.params.data.crashes);
  if (event.type === 'acp.send' && event.message.method === 'libfx/yield') yieldRequested.resolve();
};
let toolCalls = 0;
options.tools = { remember: {
  description: 'Record a marker', inputSchema: { type: 'object' }, idempotent: mode === 'rerun',
  async execute(input, context) {
    assert.equal(context.sessionId, 'portable');
    toolCalls++;
    toolStarted.resolve();
    if (toolCalls === 1) {
      if (mode === 'yield') await releaseTool.promise;
      else await new Promise(resolve => context.signal.addEventListener('abort', resolve, { once: true }));
    }
    return 'Stored marker.';
  },
} };
options.confirm = request => request.sessionId === 'portable';
const first = createGxAgent(options);
const sessionId = 'portable';
const second = createGxAgent(options);
try {
  const turn = first.session(sessionId).prompt('First durable prompt.', {messageId: 'first'});
  await toolStarted.promise;
  const handoff = first.handOff(mode === 'yield' ? {} : { within: 0 });
  if (mode === 'yield') await yieldRequested.promise;
  releaseTool.resolve();
  await handoff;
  const session = second.session(sessionId);
  assert.equal((await session.resume().result).stopReason, 'end_turn');
  let text = '';
  for await (const event of turn) if (event.type === 'text_delta') text += event.delta;
  assert.equal(text, 'Working. Recorded.');
  assert.equal(toolCalls, mode === 'rerun' ? 2 : 1);
  assert.equal((await turn.result).stopReason, 'end_turn');
  assert.deepEqual(resumedCrashes, [0]);
  assert.equal((await session.prompt('First durable prompt.', {messageId: 'first'}).result).repeated, true);
  assert.equal((await session.prompt('Remember my earlier turn.', {messageId: 'second'}).result).stopReason, 'end_turn');
  assert.equal(Buffer.from(await session.checkpoint()).subarray(0, 4).toString(), 'FXCP');
} finally { releaseTool.resolve(); await Promise.all([first.close(), second.close()]); }
