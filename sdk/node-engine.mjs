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
      if (text) {
        const inputId = update._meta?.fx?.steering?.inputId;
        return { type: 'user_message', text, ...(inputId && { id: inputId }) };
      }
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

function steeringText(input) {
  const blocks = typeof input === 'string' ? [{ type: 'text', text: input }] : input;
  if (!Array.isArray(blocks) || blocks.some(b => b?.type !== 'text' || typeof b.text !== 'string')) {
    throw new TypeError('expected text blocks');
  }
  const text = blocks.map(b => b.text).join('\n');
  if (!text || Buffer.byteLength(text) > 65536) throw new RangeError('expected 1 to 65536 bytes of text');
  return text;
}

// Use the same client over a native stream or an editor transport.
export async function connectEngine(stream, { workspace, sessionId, model, onEvent, confirm, checkpoint: initial }) {
  // fx uses the FNV-1a digest of the JSON host tool descriptors. gx
  // currently exposes built-in tools and has an empty host descriptor list.
  const checkpointMeta = { libfxVersion: 'gx', toolSchemaHash: '741638a5', model: model ?? '' };
  const requests = new Map();
  const following = [];
  let nextFollowUp;
  let resumable = false, savedTurnId = null, handedOff = false;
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
    const controller = new AbortController();
    const signal = owner ? AbortSignal.any([controller.signal, owner.controller.signal]) : controller.signal;
    owner?.permissions.set(id, controller);
    let selected;
    try {
      const choice = await confirm?.(params, signal);
      selected = choice === true ? 'allow_once' : choice;
    } catch { /* A failed confirmation declines the request. */ }
    finally {
      if (owner?.permissions.get(id) === controller) owner.permissions.delete(id);
    }
    if (ended || closing || owner !== active || signal.aborted) return;
    const optionId = params.options.some(item => item.optionId === selected) ? selected : 'reject_once';
    send({ id, result: { outcome: { outcome: 'selected', optionId } } });
  }
  function rejectWaiting(error) {
    for (const entry of following.splice(0)) entry.reject(error);
  }
  function fail(error) {
    rejectWaiting(error);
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
      } else if (msg.method === '$/cancel_request' && msg.id === undefined) {
        const id = msg.params?.requestId;
        active?.permissions.get(id)?.abort();
        active?.permissions.delete(id);
      } else if (msg.method === 'session/update' && msg.params.sessionId === sessionId) {
        const update = msg.params.update;
        const state = update._meta?.fx;
        if (update.sessionUpdate === 'session_info_update' && typeof state?.resumable === 'boolean') {
          resumable = state.resumable;
          savedTurnId = state.turnId || null;
          nextFollowUp = state.nextFollowUp;
        }
        if (active) {
          const event = turnEvent(update, active.tools);
          if (event) active.events.push(event);
        }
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
      rejectWaiting(new Error('gx engine closed'));
      active?.controller.abort();
      stream.end();
    }
    return closing.then(() => undefined);
  }
  try {
    let bytes;
    if (initial !== undefined) {
      if (sessionId) throw new TypeError('checkpoint requires a fresh session');
      if (initial instanceof ArrayBuffer) bytes = new Uint8Array(initial);
      else if (ArrayBuffer.isView(initial)) bytes = new Uint8Array(initial.buffer, initial.byteOffset, initial.byteLength);
      else throw new TypeError('expected checkpoint bytes');
      if (bytes.length > 4 * 1024 * 1024) throw new RangeError('checkpoint is too large');
      bytes = Buffer.from(bytes).toString('base64');
    }
    emit('runtime.start');
    const info = await request('initialize', { protocolVersion: 1, clientCapabilities: { session: { notices: {} } }, _meta: { fx: { terminal: false } } });
    if (info.agentInfo?.version) checkpointMeta.libfxVersion = 'gx/' + info.agentInfo.version;
    const session = await request(sessionId ? 'session/load' : 'session/new', { cwd: resolve(workspace), mcpServers: [], sessionId });
    if (!sessionId) sessionId = session.sessionId;
    if (bytes !== undefined) {
      const { checkpointMeta: saved } = await request('libfx/restore', { sessionId, checkpoint: bytes });
      if (saved) {
        const changed = Object.keys(checkpointMeta).filter(key => saved[key] && saved[key] !== checkpointMeta[key]);
        if (changed.length) emit('checkpoint.mismatch', { sessionId, changed, saved, current: { ...checkpointMeta } });
      }
    }
    emit('runtime.ready');
  } catch (err) {
    await close().catch(() => {});
    throw err;
  }
  function checkIdle() {
    if (ended || closing) throw new Error('gx engine closed');
    if (handedOff) throw new Error('gx engine handed off its session; reopen it to continue');
    if (active) throw new Error('gx engine already has an active turn');
  }
  function prompt(input, { signal, turnId = randomUUID(), yieldAt } = {}) {
    checkIdle();
    if (typeof turnId !== 'string' || !/^[A-Za-z0-9._-]{1,128}$/.test(turnId)) throw new TypeError('invalid turnId');
    const blocks = typeof input === 'string' ? [{ type: 'text', text: input }] : input;
    if (!Array.isArray(blocks) || !blocks.length) throw new TypeError('expected prompt text or content blocks');
    return start(blocks, signal, turnId, false, false, yieldAt);
  }
  function resume({ signal, yieldAt } = {}) {
    checkIdle();
    if (resumable) return start([], signal, savedTurnId, true, false, yieldAt);
    if (!nextFollowUp) return null;
    return startFollowUp(nextFollowUp, signal, yieldAt);
  }
  function startFollowUp(id, signal, yieldAt) {
    const turn = start([], signal, id, false, true, yieldAt);
    if (nextFollowUp === id) nextFollowUp = undefined;
    if (following[0]?.id === id) following.shift().resolve(turn);
    return turn;
  }
  function advance() {
    const entry = following[0];
    if (!entry?.stored || active || closing || ended || handedOff || resumable) return;
    startFollowUp(entry.id);
  }
  function followUp(input) {
    const id = 'in_' + randomUUID();
    let resolve, reject;
    const started = new Promise((ok, fail) => { resolve = ok; reject = fail; });
    started.catch(() => {});
    const entry = { id, resolve, reject, stored: false };
    const accepted = (async () => {
      if (ended || closing || handedOff) throw new Error('gx engine cannot accept follow-ups');
      const text = steeringText(input);
      following.push(entry);
      const acknowledgment = await request('libfx/follow_up', { sessionId, id, text });
      entry.stored = true;
      advance();
      return acknowledgment;
    })();
    accepted.catch(error => {
      const index = following.indexOf(entry);
      if (index !== -1) following.splice(index, 1);
      reject(error);
      advance();
    });
    return Object.assign(started, { id, accepted });
  }
  function start(blocks, signal, turnId, recovery, followUp = false, yieldAt) {
    if (yieldAt !== undefined && (!Number.isSafeInteger(yieldAt) || yieldAt <= 0)) {
      throw new TypeError('yieldAt must be a positive integer in milliseconds since the epoch');
    }
    let yieldRequest;
    const events = new Readable({ objectMode: true, read() {} });
    const controller = new AbortController();
    const turn = { events, tools: new Map(), permissions: new Map(), controller };
    active = turn;
    function cancel({ reason } = {}) {
      if (reason !== undefined && reason !== 'handoff') throw new TypeError('invalid cancellation reason');
      if (active !== turn || controller.signal.aborted || closing || ended) return;
      handedOff = reason === 'handoff';
      if (handedOff) rejectWaiting(new Error('gx engine handed off its session'));
      controller.abort();
      send({ method: 'session/cancel', params: { sessionId, _meta: { fx: { handoff: handedOff } } } });
    }
    const result = request('session/prompt', { sessionId, prompt: blocks, _meta: { fx: { turnId, continueRecovery: recovery, followUp, yieldAt } } })
      .finally(() => {
        active = undefined;
        signal?.removeEventListener('abort', cancel);
        controller.abort();
        events.push(null);
        advance();
      });
    result.catch(() => {});
    signal?.addEventListener('abort', cancel, { once: true });
    if (signal?.aborted) cancel();
    return {
      id: turnId, cancel, result,
      yield() {
        if (active !== turn || controller.signal.aborted) return Promise.resolve();
        yieldRequest ??= request('libfx/yield', { sessionId }).then(() => undefined);
        return yieldRequest;
      },
      steer(input, id = 'in_' + randomUUID()) {
        const accepted = (async () => {
          if (active !== turn || controller.signal.aborted) throw new Error('no prompt is running');
          return request('libfx/steer', { sessionId, text: steeringText(input), id });
        })();
        return Object.assign(accepted, { id });
      },
      async withdraw(id) {
        if (active !== turn || controller.signal.aborted) return 'already_placed';
        const reply = await request('libfx/withdraw', { sessionId, id });
        return reply.result;
      },
      async *[Symbol.asyncIterator]() {
        try { yield* events; await result; }
        finally { cancel(); }
      },
    };
  }
  async function checkpoint() {
    checkIdle();
    const result = await request('libfx/checkpoint', { sessionId, checkpointMeta });
    return new Uint8Array(Buffer.from(result.checkpoint, 'base64'));
  }
  return { sessionId, prompt, resume, followUp, checkpoint, close };
}
