import { randomUUID } from 'node:crypto';
import { once } from 'node:events';
import { resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { Readable } from 'node:stream';

function turnEvent(update, tools) {
  const id = update.toolCallId;
  const text = update.content?.text;
  switch (update.sessionUpdate) {
    case 'agent_message_chunk':
      if (text && !text.startsWith('[context]')) return { type: 'text_delta', delta: text };
      break;
    case 'agent_thought_chunk':
      if (text) return { type: 'reasoning_delta', delta: text };
      break;
    case 'user_message_chunk':
      if (text) return { type: 'user_message', text };
      break;
    case 'tool_call':
      if (tools.has(id)) break;
      tools.set(id, update.name ?? update.title ?? 'tool');
      return { type: 'tool_start', id, name: tools.get(id), input: update.rawInput };
    case 'tool_call_update':
      if (update.status === 'completed' || update.status === 'failed') {
        const content = update.content?.find(item => item.content?.type === 'text')?.content.text;
        return { type: 'tool_end', id, name: tools.get(id) ?? 'tool', content, isError: update.status === 'failed' };
      }
  }
}

// Use the same client over a native stream or an editor transport.
export async function connectEngine(stream, { workspace, sessionId, onEvent, confirm }) {
  const requests = new Map();
  let active, closing, ended = false, seq = 0;
  function emit(type, fields = {}) {
    onEvent?.({ type, timestamp: performance.now(), ...fields });
  }
  function send(frame) {
    const message = { jsonrpc: '2.0', ...frame };
    emit('acp.send', { message });
    stream.write(JSON.stringify(message) + '\n');
  }
  function request(method, params) {
    return new Promise((resolve, reject) => {
      if (ended || closing) throw new Error('gx engine closed');
      const id = ++seq;
      requests.set(id, { resolve, reject });
      try { send({ id, method, params }); }
      catch (err) { requests.delete(id); reject(err); }
    });
  }
  async function permission({ id, params }, owner) {
    let selected;
    try {
      const choice = await confirm?.(params, owner?.controller.signal);
      selected = choice === true ? 'allow_once' : choice;
    } catch { /* A failed confirmation declines the request. */ }
    if (ended || closing || owner !== active || owner?.controller.signal.aborted) return;
    const optionId = params.options.some(item => item.optionId === selected) ? selected : 'reject_once';
    send({ id, result: { outcome: { outcome: 'selected', optionId } } });
  }
  function fail(error) {
    ended = true;
    for (const pending of requests.values()) pending.reject(error);
    requests.clear();
  }
  stream.on('error', fail);
  const closed = once(stream, 'close');
  closed.catch(() => {});
  const lines = createInterface({ input: stream });
  lines.on('close', () => fail(new Error('gx core closed its output')));
  lines.on('line', line => {
    try {
      const msg = JSON.parse(line);
      emit('acp.receive', { message: msg });
      if (msg.method === 'session/request_permission') {
        permission(msg, active).catch(err => stream.destroy(err));
      } else if (msg.method === 'session/update' && active && msg.params.sessionId === sessionId) {
        const event = turnEvent(msg.params.update, active.tools);
        if (event) active.events.push(event);
      } else if (msg.method && msg.id != null) {
        send({ id: msg.id, error: { code: -32601, message: 'Unsupported client method' } });
      } else if (!msg.method && requests.has(msg.id)) {
        const pending = requests.get(msg.id);
        requests.delete(msg.id);
        if (msg.error) pending.reject(Object.assign(new Error(msg.error.message), { code: msg.error.code }));
        else pending.resolve(msg.result);
      }
    } catch (err) { stream.destroy(err); }
  });
  function close() {
    if (!closing) {
      closing = closed;
      active?.controller.abort();
      stream.end();
    }
    return closing.then(() => undefined);
  }
  try {
    emit('runtime.start');
    await request('initialize', { protocolVersion: 1, clientCapabilities: {}, _meta: { fx: { terminal: false } } });
    const session = await request(sessionId ? 'session/load' : 'session/new', { cwd: resolve(workspace), mcpServers: [], sessionId });
    if (!sessionId) sessionId = session.sessionId;
    emit('runtime.ready');
  } catch (err) {
    await close().catch(() => {});
    throw err;
  }
  function prompt(input, { signal, turnId = randomUUID() } = {}) {
    if (ended || closing) throw new Error('gx engine closed');
    if (active) throw new Error('gx engine already has an active turn');
    const blocks = typeof input === 'string' ? [{ type: 'text', text: input }] : input;
    if (!Array.isArray(blocks) || !blocks.length) throw new TypeError('expected prompt text or content blocks');
    const events = new Readable({ objectMode: true, read() {} });
    const controller = new AbortController();
    const turn = { events, tools: new Map(), controller };
    active = turn;
    function cancel() {
      if (active !== turn || controller.signal.aborted || closing || ended) return;
      controller.abort();
      send({ method: 'session/cancel', params: { sessionId } });
    }
    const result = request('session/prompt', { sessionId, prompt: blocks, _meta: { fx: { turnId } } })
      .finally(() => {
        active = undefined;
        signal?.removeEventListener('abort', cancel);
        controller.abort();
        events.push(null);
      });
    result.catch(() => {});
    signal?.addEventListener('abort', cancel, { once: true });
    if (signal?.aborted) cancel();
    return {
      id: turnId, cancel, result,
      async *[Symbol.asyncIterator]() {
        try { yield* events; await result; }
        finally { cancel(); }
      },
    };
  }
  return { sessionId, prompt, close };
}
