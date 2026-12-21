import assert from 'node:assert/strict';
import { createGxAgent, memory } from '../node.mjs';

const [workspace, nativeAddon, mode] = process.argv.slice(2);
const options = { workspace, stateDir: workspace, nativeAddon, durability: memory(), handOffOnSigterm: false };
const toolStarted = Promise.withResolvers();
const releaseTool = Promise.withResolvers();
const yieldRequested = Promise.withResolvers();
const ending = Promise.withResolvers();
let handoffId;
const resumedCrashes = [];
options.onEvent = event => {
  if (event.type === 'acp.receive' && event.message.params?.type === 'turn_resumed') resumedCrashes.push(event.message.params.data.crashes);
  if (event.type === 'acp.send' && event.message.method === (mode.startsWith('cancel-') ? 'libfx/steer' : 'libfx/handoff')) handoffId = event.message.id;
  if (event.type === 'acp.receive' && handoffId !== undefined && event.message.id === handoffId) ending.resolve(event.message);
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
      if (mode === 'yield' || mode === 'image-tool') await releaseTool.promise;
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
  if (mode.startsWith('image-') || mode.startsWith('cancel-')) {
    const cancel = mode.startsWith('cancel-');
    const next = cancel ? 'after' : 'picture';
    if (mode.endsWith('-tool')) await toolStarted.promise;
    else {
      for await (const event of turn) if (event.type === 'text_delta') break;
    }
    const session = first.session(sessionId);
    if (cancel) {
      await session.steer('After cancellation.', {messageId: next});
      assert.equal((await ending.promise).result.id, next);
      await session.cancel();
    } else {
      const data = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=';
      await session.steer([{type:'text', text:'Review this.'}, {type:'image', mimeType:'image/png', data}], {messageId:'picture'});
      if (mode === 'image-tool') await session.steer('Keep it small.', {messageId:'extra'});
      assert.equal((await ending.promise).result, null);
    }
    releaseTool.resolve();
    assert.equal((await turn.result).stopReason, 'cancelled');
    const starts = [];
    let pending = '';
    for await (const chunk of session.stream(0).pipeThrough(new TextDecoderStream())) {
      const lines = (pending + chunk).split('\n');
      pending = lines.pop();
      const entries = lines.map(line => JSON.parse(line));
      for (const e of entries) if (e.type === 'turn_start') starts.push(e.messageId);
      if (entries.some(e => e.type === 'turn_end' && e.messageId === next && e.stopReason === 'end_turn')) break;
    }
    assert.deepEqual(starts, ['first', next]);
    assert.equal(toolCalls, mode.endsWith('-tool') ? 1 : 0);
    if (cancel) {
      await first.close();
      assert.equal((await second.session(sessionId).prompt('After reopening.').result).stopReason, 'end_turn');
    }
  } else {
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
  }
} finally { releaseTool.resolve(); await Promise.all([first.close(), second.close()]); }
