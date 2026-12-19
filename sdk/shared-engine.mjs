import { sessionObserver } from './observation.mjs';
import { openJournal, encodeRestoreRecords, copyJournalSnapshot, FxJournalVersionError } from './journal.mjs';
export { FxJournalVersionError };
import { promptBlocks, preparePromptImages } from './prompt-input.mjs';
import { hostTools, hostResult, hostReply } from './host-tools.mjs';
import { byteLength, utf8, base64, fromBase64 } from './bytes.mjs';

// Read one ACP frame at a time. The caller can stop pulling while its turn
// consumer catches up, including between two frames in a single pipe read.
async function* coreMessages(stream) {
  const decoder = new TextDecoder('utf-8', { fatal: true });
  const limit = 64 * 1024 * 1024;
  let storage = new Uint8Array(0), buffered = 0;
  for await (const chunk of stream) {
    const bytes = typeof chunk === 'string' ? utf8(chunk) : chunk;
    let start = 0;
    while (start < bytes.length) {
      const end = bytes.indexOf(10, start);
      const part = bytes.subarray(start, end < 0 ? bytes.length : end);
      const length = buffered + part.length;
      if (length + (end < 0 ? 0 : 1) > limit) throw new RangeError('core output message exceeds 64 MiB');
      let frame = part;
      if (buffered || end < 0) {
        if (storage.length < length) {
          const grown = new Uint8Array(Math.min(limit, Math.max(length, storage.length * 2, 4096)));
          grown.set(storage.subarray(0, buffered));
          storage = grown;
        }
        storage.set(part, buffered);
        buffered = length;
        if (end < 0) break;
        frame = storage.subarray(0, length);
      }
      if (length) yield { message: JSON.parse(decoder.decode(frame)), size: length + 1 };
      buffered = 0;
      if (storage.length > 1024 * 1024) storage = new Uint8Array(0);
      start = end + 1;
    }
  }
  if (buffered) throw new Error('core output ended within a message');
}

function toolStartInput(rawInput) {
  if (rawInput == null) return {};
  const bytes = utf8(JSON.stringify(rawInput));
  const limit = 64 * 1024;
  if (bytes.length <= limit) return { input: rawInput };
  let end = limit;
  while ((bytes[end] & 0xc0) === 0x80) end--;
  return { inputTruncated: true, inputPreview: new TextDecoder().decode(bytes.subarray(0, end)) };
}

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
      if (update.content?.type === 'text') {
        const inputId = update._meta?.fx?.steering?.inputId;
        return { type: 'user_message', text, ...(typeof inputId === 'string' && { id: inputId }) };
      }
      break;
    case 'tool_call': {
      const started = tools.has(id);
      const name = update.name || update.toolName || update.title || 'tool';
      tools.set(id, name);
      if (!started) return { type: 'tool_start', id, name, ...toolStartInput(update.rawInput) };
      break;
    }
    case 'tool_call_update':
      if (update.status === 'completed' || update.status === 'failed') {
        const content = update.content?.find(item => item.content?.type === 'text')?.content.text;
        return { type: 'tool_end', id, name: tools.get(id) ?? update.title ?? 'tool', ...(content !== undefined && { content }), isError: update.status === 'failed' };
      }
  }
}

const sdkStopReasons = new Map([
  ['max_tokens', 'max_output_tokens'], ['max_turn_requests', 'max_model_turns'], ['refusal', 'refused'],
]);

function turnResult(reply, cancelled) {
  const usage = {};
  for (const key of ['inputTokens', 'outputTokens', 'cacheReadTokens', 'cacheWriteTokens', 'reasoningTokens']) {
    if (Number.isSafeInteger(reply.usage?.[key])) usage[key] = reply.usage[key];
  }
  const stopReason = cancelled ? 'cancelled' : sdkStopReasons.get(reply.stopReason) ?? reply.stopReason;
  return { stopReason, usage };
}

function validInputId(id) {
  return typeof id === 'string' && /^[A-Za-z0-9._-]{1,128}$/.test(id);
}

function steeringText(input) {
  const blocks = typeof input === 'string' ? [{ type: 'text', text: input }] : input;
  if (!Array.isArray(blocks) || blocks.some(b => b?.type !== 'text' || typeof b.text !== 'string')) {
    throw new TypeError('expected text blocks');
  }
  const text = blocks.map(b => b.text).join('\n');
  if (!text) throw new TypeError('steering text cannot be empty');
  if (byteLength(text) > 65536) throw new RangeError('steering text exceeds 65536 bytes');
  return text;
}

// Use the same client over a native stream or an editor transport.
export const durableEngine = Symbol('gx.durableEngine');
export const credentialSession = Symbol('gx.credentialSession');
export const durableSessionId = Symbol('gx.durableSessionId');

export async function connectEngine(stream, { workspace, sessionId, [durableSessionId]: durableId, [credentialSession]: identity, model, observer, onEvent, confirm, tools, toolContext, resizeImage, writeCheckpointImage, [Symbol.for('libfx.imageWindow')]: imageWindow, checkpoint: initialCheckpoint, journalSnapshot, journalRecords, persistence, checkpointAfterBytes }) {
  let registry, journal, journalFailure, journalFailureReported = false;

  const observation = observer && sessionObserver(observer, () => sessionId);
  const checkpointMeta = { libfxVersion: 'gx', toolSchemaHash: '', model: model ?? '' };
  const requests = new Map();
  const following = [];
  let nextFollowUp, lastTurnId, runningCalls = [], decidingRecovery = false;
  let resumable = false, savedTurnId = null, handedOff = false;
  let active, closing, coreFailure, ended = false, seq = 0;
  function emit(type, fields = {}) {
    try { onEvent?.({ type, timestamp: performance.now(), ...fields }); } catch { /* Observers cannot stop the engine. */ }
  }
  let imageBatches = false, attachmentIds = false, nextAttachmentId = 1;
  function send(frame, beforeWrite, images) {
    const message = { jsonrpc: '2.0', ...frame };
    emit('acp.send', { message });
    if (beforeWrite && !beforeWrite()) return false;
    const line = JSON.stringify(message) + '\n';
    if (images?.length) {
      // Queue the batch and its frame together after observer cancellation.
      const tail = utf8(line);
      const headerSize = attachmentIds ? 8 : 4;
      const packet = new Uint8Array(2 + images.reduce((n, image) => n + headerSize + image.data.length, tail.length));
      const lengths = new DataView(packet.buffer);
      packet[1] = images.length;
      let offset = 2;
      for (const {data:image, attachment} of images) {
        if (attachmentIds) {
          lengths.setUint32(offset, attachment);
          offset += 4;
        }
        lengths.setUint32(offset, image.length);
        packet.set(image, offset + 4);
        offset += 4 + image.length;
      }
      packet.set(tail, offset);
      stream.write(packet);
    } else stream.write(line);
    return true;
  }
  function request(method, params, beforeWrite, onWritten, images) {
    return new Promise((resolve, reject) => {
      if (ended || stream.writableEnded) throw coreFailure ?? new Error('gx engine closed');
      const id = ++seq;
      requests.set(id, { resolve, reject });
      try {
        if (!send({ id, method, params }, beforeWrite, images)) {
          requests.delete(id);
          resolve({ stopReason: 'cancelled', usage: {} });
        } else onWritten?.();
      } catch (err) { requests.delete(id); reject(err); }
    });
  }
  async function permission({ id, params }, owner) {
    const controller = new AbortController();
    const signal = owner ? AbortSignal.any([controller.signal, owner.controller.signal]) : controller.signal;
    if (signal.aborted) return;
    owner?.permissions.set(id, controller);
    let selected;
    try {
      const choice = await confirm?.(durableId ? { ...params, sessionId: durableId } : params, signal);
      selected = choice === true ? 'allow_once' : choice;
    } catch { /* A failed confirmation declines the request. */ }
    finally {
      if (owner?.permissions.get(id) === controller) owner.permissions.delete(id);
    }
    if (ended || closing || owner !== active || signal.aborted) return;
    const optionId = params.options.some(item => item.optionId === selected) ? selected : 'reject_once';
    send({ id, result: { outcome: { outcome: 'selected', optionId } } });
  }
  async function executeTool({ id, params }, owner) {
    const execute = registry?.executors.get(params?.name);
    if (!owner || params.sessionId !== sessionId || owner.controller.signal.aborted) {
      send({ id, result: { content: 'Host tool is unavailable', isError: true } });
      return;
    }
    const controller = new AbortController();
    const signal = AbortSignal.any([controller.signal, owner.controller.signal]);
    owner.permissions.set(id, controller);
    let result, onAbort;
    const stopped = new Promise(resolve => { onAbort = () => resolve(); });
    signal.addEventListener('abort', onAbort, { once: true });
    try {
      if (!execute) throw new Error(`unknown host tool: ${params.name}`);
      const options = { signal, sessionId: durableId ?? sessionId, executionId: params.toolCallId, ...(toolContext !== undefined && { context: toolContext }) };
      const scope = observation?.tool(params.toolCallId, signal);
      if (scope) options.observation = scope;
      const value = await Promise.race([execute(params.input, options), stopped]);
      if (!signal.aborted) result = await hostResult(value, signal, writeCheckpointImage);
    } catch (err) {
      result = { text: err instanceof Error ? err.message : String(err), isError: true };
      if (err?.toolResult?.type === 'libfx.tool-result' && !signal.aborted) {
        try { result = { ...await hostResult(err.toolResult, signal, writeCheckpointImage), isError: true }; } catch {}
      }
    } finally {
      signal.removeEventListener('abort', onAbort);
      owner.permissions.delete(id);
    }
    if (signal.aborted || active !== owner || ended || closing) return;
    if (result.isError && result.text === '' && !result.images) result.text = `Tool ${params.name} failed without a message`;
    send({ id, result: hostReply(id, result) });
  }
  function rejectWaiting(error) {
    for (const entry of following.splice(0)) entry.reject(error);
  }
  function fail(error, code = 1) {
    if (ended) return;
    ended = true;
    if (code !== 0) coreFailure = error;
    rejectWaiting(error);
    active?.controller.abort();
    for (const pending of requests.values()) pending.reject(error);
    requests.clear();
    emit('runtime.exit', {code});
  }
  stream.onError(fail);
  const closed = stream.closedPromise;
  closed.catch(() => {});
  function appendJournal(type, data, extra, turnId, barrier = true) {
    return journal.append(type, data, extra, turnId, barrier).catch(error => {
      if (!journalFailure) {
        journalFailure = error;
        const cause = error.cause;
        const name = cause instanceof Error ? cause.name : 'Error';
        emit('journal.error', {error: name});
        observation?.journal('journal.error', {error: name, fenced: cause?.code === 'FX_FENCED' || cause?.cause?.code === 'FX_FENCED'});
        active?.cancel();
        rejectWaiting(journalFailure);
      }
      throw journalFailure;
    });
  }
  async function receive() {
    for await (const { message: msg, size } of coreMessages(stream)) {
      if (msg.method === 'libfx/hook') {
        if (observation && msg.params?.version === 1 && msg.params.rootSessionId === sessionId) {
          if (handedOff && msg.params.type === 'turn.end') msg.params.data.handoff = true;
          observation.publish(msg.params);
        }
        continue;
      }
      emit('acp.receive', { message: msg });
      if (msg.method === 'libgx/journal_append') {
        if (!journal || !active || msg.params?.sessionId !== sessionId) {
          send({ id: msg.id, error: { code: -32602, message: 'No active journal' } });
          continue;
        }
        const { type, data } = msg.params;
        if (handedOff) {
          send({ id: msg.id, error: { code: -32800, message: 'Session handed off' } });
          continue;
        }
        const extra = {};
        let barrier = type !== 'tool_result';
        if (type === 'turn_progress' || type === 'compacted_progress') {
          barrier = active.firstProgress || active.placedInputs.length > 0 || type === 'compacted_progress';
          if (active.firstProgress && !active.recovery && active.id) extra.turnId = active.id;
          active.firstProgress = false;
          if (active.placedInputs.length) extra.inputs = active.placedInputs.splice(0);
        }
        const stored = appendJournal(type, data, extra, active.id, barrier);
        if (barrier) {
          stored.then(
            () => send({ id: msg.id, result: true }),
            () => send({ id: msg.id, error: { code: -32603, message: 'journal append failed' } }),
          ).catch(error => stream.destroy(error));
        } else {
          stored.catch(() => {}); // appendJournal stops the turn on a failed background write.
          send({ id: msg.id, result: true });
        }
      } else if (msg.method === 'libfx/tool_call') {
        executeTool(msg, active).catch(err => stream.destroy(err));
      } else if (msg.method === 'session/request_permission') {
        permission(msg, active).catch(err => stream.destroy(err));
      } else if (msg.method === '$/cancel_request' && msg.id === undefined) {
        const id = msg.params?.requestId;
        active?.permissions.get(id)?.abort();
        active?.permissions.delete(id);
      } else if (msg.method === 'session/update' && msg.params.sessionId === sessionId) {
        const update = msg.params.update;
        const state = update._meta?.fx;
        if (journal && active && update.sessionUpdate === 'user_message_chunk' && state?.steering?.inputId) active.placedInputs.push(state.steering.inputId);
        if (update.sessionUpdate === 'session_info_update' && typeof state?.resumable === 'boolean') {
          resumable = state.resumable;
          runningCalls = state.runningCalls ?? [];
          savedTurnId = state.turnId || null;
          lastTurnId = state.lastTurnId || null;
          nextFollowUp = state.nextFollowUp;
        }
        if (active) {
          const event = turnEvent(update, active.tools);
          if (event) await active.push(event, size);
        }
      } else if (msg.method && msg.id != null) {
        send({ id: msg.id, error: { code: -32601, message: 'Unsupported client method' } });
      } else if (!msg.method && requests.has(msg.id)) {
        const pending = requests.get(msg.id);
        requests.delete(msg.id);
        if (msg.error) {
          const { data } = msg.error;
          const error = Object.assign(new Error(msg.error.message), { code: msg.error.code });
          error[Symbol.for('libfx.coreAnswered')] = true;
          if (data?.code === 'crash_loop') error.code = data.code;
          if (typeof data?.model === 'string' && ['fast', 'effort', 'ultrafast'].includes(data.capability) &&
              data.code === 'LIBFX_MODEL_UNSUPPORTED_' + data.capability.toUpperCase()) {
            Object.assign(error, { code: data.code, model: data.model, capability: data.capability });
          }
          pending.reject(error);
        } else pending.resolve(msg.result);
      }
    }
    fail(new Error('gx core closed its output'), stream.writableEnded ? 0 : 1);
  }
  emit('runtime.start');
  emit('runtime.ready');
  const received = receive().catch(err => { fail(err); stream.destroy(err); });
  let checkpointing, checkpointTail;
  function maybeCheckpoint() {
    if (!journal || ended || stream.writableEnded || handedOff || journalFailure || active || nextFollowUp) return;
    if (checkpointing) {
      // The next turn may finish while its predecessor is still being saved.
      checkpointing.then(() => { if (!checkpointing) maybeCheckpoint(); });
      return;
    }
    checkpointing = saveJournalCheckpoint(checkpointAfterBytes ?? 1024 * 1024).catch(error => {
      emit('checkpoint.error', { error: error?.name ?? 'Error', message: error?.message ?? String(error) });
    }).finally(() => { checkpointing = undefined; });
  }
  function saveJournalCheckpoint(threshold) {
    return journal.checkpoint(threshold, async position => {
      const response = await request('libfx/snapshot', { sessionId, ...position, lastTurnId: position.lastTurnId ?? lastTurnId ?? '',
        checkpointMeta, namedImages: writeCheckpointImage !== undefined });
      return response.snapshot ? fromBase64(response.snapshot) : null;
    }).then(saved => {
      if (saved) emit('checkpoint.save', saved);
    });
  }
  function close() {
    if (closing) return closing;
    const turn = active;
    const wasEnded = ended;
    closing = Promise.resolve().then(async () => {
      // A cancellation can still commit a journal record and start a checkpoint.
      await turn?.result?.catch(() => {});
      await checkpointTail;
      while (checkpointing) await checkpointing;
      stream.end();
      if (wasEnded) await closed.catch(() => {});
      else await closed;
      await received;
      try {
        await journal?.settled();
      } catch (error) {
        if (error !== journalFailure || !journalFailureReported) {
          journalFailureReported = true;
          throw error;
        }
      }
    });
    rejectWaiting(new Error('gx engine closed'));
    turn?.cancel();
    return closing;
  }
  try {
    if (resizeImage !== undefined && typeof resizeImage !== 'function') throw new TypeError('resizeImage must be a function');
    if (writeCheckpointImage !== undefined && typeof writeCheckpointImage !== 'function') throw new TypeError('writeCheckpointImage must be a function');
    if (initialCheckpoint !== undefined && journalSnapshot !== undefined) throw new TypeError('specify either checkpoint or journalSnapshot');
    let records;
    if (checkpointAfterBytes !== undefined) {
      if (persistence === undefined) throw new TypeError('checkpointAfterBytes needs persistence');
      if (!Number.isSafeInteger(checkpointAfterBytes) || checkpointAfterBytes < 0) throw new RangeError('checkpointAfterBytes must be a non-negative integer');
    }
    if (persistence !== undefined) {
      if (sessionId || initialCheckpoint !== undefined || journalSnapshot !== undefined || journalRecords !== undefined) throw new TypeError('persistence requires a fresh local session');
      journal = await openJournal(persistence, fields => emit('journal.append', fields), receipt => observation?.journal('journal.commit', receipt));
      journalSnapshot = journal.snapshot;
      records = journal.records;
    }
    if (persistence === undefined && journalSnapshot !== undefined) journalSnapshot = copyJournalSnapshot(journalSnapshot);
    if (journalRecords !== undefined) {
      if (sessionId || initialCheckpoint !== undefined) throw new TypeError('journalRecords requires a fresh session');
      records = await encodeRestoreRecords(journalRecords, journalSnapshot);
    }
    const initial = journalSnapshot === undefined ? initialCheckpoint : journalSnapshot;
    let bytes;
    if (initial !== undefined) {
      if (sessionId) throw new TypeError('checkpoint requires a fresh session');
      if (initial instanceof ArrayBuffer) bytes = new Uint8Array(initial);
      else if (ArrayBuffer.isView(initial)) bytes = new Uint8Array(initial.buffer, initial.byteOffset, initial.byteLength);
      else throw new TypeError('expected checkpoint bytes');
      if (bytes.length > 4 * 1024 * 1024) throw new RangeError('checkpoint is too large');
      bytes = base64(bytes);
    }
    registry = hostTools(tools);
    checkpointMeta.toolSchemaHash = registry.hash;
    const info = await request('initialize', { protocolVersion: 1, clientCapabilities: { session: { notices: {} }, ...(tools !== undefined && { libfx: { tools: registry.descriptors } }) }, _meta: { fx: { terminal: false, imageBatches: true, attachmentIds: true } } });
    imageBatches = info.agentCapabilities?._meta?.fx?.imageBatches === true;
    attachmentIds = imageBatches && info.agentCapabilities?._meta?.fx?.attachmentIds === true;
    if (journal && info.agentCapabilities?._meta?.fx?.journalWriter !== true) throw new Error('gx core does not support live journal writes');
    if (info.agentInfo?.version) checkpointMeta.libfxVersion = 'gx/' + info.agentInfo.version;
    const session = await request(sessionId ? 'session/load' : 'session/new', { cwd: workspace, mcpServers: [], sessionId, ...(observer && { _meta: { fx: { hooks: { captureContent: observer.captureContent } } } }), ...(writeCheckpointImage && { imageWindow: imageWindow ?? {} }) });
    if (observer && session._meta?.fx?.hooksVersion !== 1) throw new Error('Semantic hooks require a gx core with hooks version 1');
    if (!sessionId) sessionId = session.sessionId;
    if (identity) identity.id = durableId ?? sessionId;
    let restoredTurns = 0;
    if (bytes !== undefined || records?.length) {
      const journalRestore = journalSnapshot !== undefined || records !== undefined;
      const { checkpointMeta: saved, turns } = await request(journalRestore ? 'libfx/restore_snapshot' : 'libfx/restore', { sessionId, checkpoint: bytes, journalRecords: records }).catch(error => {
        if (!journalRestore) throw error;
        if (error.code === -32011 || error.code === -32012) {
          const image = error.message;
          const message = error.code === -32011 ? `libfx journal names an image the store does not hold: ${image}` : 'libfx image does not match its name';
          throw Object.assign(new Error(message, {cause: error}), {code: 'FX_JOURNAL_IMAGE_MISSING', image});
        }
        if (error.code !== -32602) throw error;
        switch (error.message) {
          case 'libfx journal is too large':
          case 'libfx journal holds more than 1024 turns':
            throw Object.assign(new RangeError(error.message, {cause: error}), {code: 'FX_JOURNAL_TOO_LARGE'});
          case 'libfx journal events are out of order':
          case 'Invalid libfx journal':
          case 'invalid engine checkpoint':
          case 'unsupported history in engine checkpoint':
            throw Object.assign(new Error(error.message, {cause: error}), {code: 'FX_JOURNAL_INVALID'});
          default:
            throw error;
        }
      });
      restoredTurns = turns;
      if (saved) {
        const changed = Object.keys(checkpointMeta).filter(key => saved[key] && saved[key] !== checkpointMeta[key]);
        if (changed.length) emit('checkpoint.mismatch', { sessionId: durableId ?? sessionId, changed, saved, current: { ...checkpointMeta } });
      }
    }
    if (journal) {
      emit('journal.open', {events: journal.eventCount, checkpoint: journal.snapshot !== undefined, turns: restoredTurns, resumable});
      observation?.journal('journal.restore', {...journal.loaded, resumable, openTurnId: savedTurnId, lastTurnId: lastTurnId ?? null});
    }
  } catch (err) {
    await close().catch(() => {});
    if (err.code === -32010) throw new FxJournalVersionError(err.message, { cause: err });
    throw err;
  }
  function checkIdle(activeMessage = 'gx engine already has an active turn') {
    if (journalFailure) { journalFailureReported = true; throw journalFailure; }
    if (ended || closing) throw new Error('gx engine closed');
    if (handedOff) throw new Error('gx engine handed off its session; reopen it to continue');
    if (active || decidingRecovery) throw new Error(activeMessage);
  }
  function checkAmbiguousCallback(callback) {
    if (callback !== undefined && typeof callback !== 'function') throw new TypeError('onAmbiguous must be a function');
  }
  function prompt(input, { signal, turnId = 'turn_' + crypto.randomUUID(), yieldAt, onAmbiguous } = {}) {
    checkAmbiguousCallback(onAmbiguous);
    checkIdle();
    if (!validInputId(turnId)) throw new TypeError('invalid turnId');
    if (resumable && turnId === savedTurnId) return start([], signal, turnId, true, false, yieldAt, false, onAmbiguous);
    if (turnId === lastTurnId) return start([], signal, turnId, false, false, yieldAt, true);
    return start(promptBlocks(input, resizeImage !== undefined, false, imageBatches), signal, turnId, false, false, yieldAt);
  }
  function resume({ signal, yieldAt, onAmbiguous, [Symbol.for('libfx.resumeAfterCutoff')]: afterCutoff } = {}) {
    checkAmbiguousCallback(onAmbiguous);
    checkIdle();
    if (resumable) return start([], signal, savedTurnId, true, false, yieldAt, false, onAmbiguous, afterCutoff === true);
    if (!nextFollowUp) return null;
    return startFollowUp(nextFollowUp, signal, yieldAt);
  }
  function startFollowUp(id, signal, yieldAt) {
    const wasAborted = signal?.aborted;
    const turn = start([], signal, id, false, true, yieldAt);
    if (wasAborted) return turn;
    if (nextFollowUp === id) nextFollowUp = undefined;
    if (following[0]?.id === id) following.shift().resolve(turn);
    return turn;
  }
  function advance() {
    const entry = following[0];
    if (!entry?.stored || journalFailure || active || closing || ended || handedOff || resumable) return;
    startFollowUp(entry.id);
  }
  function followUp(input) {
    const id = 'in_' + crypto.randomUUID();
    let resolve, reject;
    const started = new Promise((ok, fail) => { resolve = ok; reject = fail; });
    started.catch(() => {});
    const entry = { id, resolve, reject, stored: false };
    const accepted = (async () => {
      if (journalFailure) { journalFailureReported = true; throw journalFailure; }
      if (ended || closing || handedOff) throw new Error('gx engine cannot accept follow-ups');
      const text = steeringText(input);
      following.push(entry);
      const acknowledgment = await request('libfx/follow_up', { sessionId, id, text });
      if (journal) await appendJournal('input_accepted', { id, text, kind: 'follow_up' });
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
  function start(blocks, signal, turnId, recovery, followUp = false, yieldAt, alreadyEnded = false, onAmbiguous, afterCutoff = false) {
    if (yieldAt !== undefined && (!Number.isSafeInteger(yieldAt) || yieldAt <= 0)) {
      throw new TypeError('yieldAt must be a positive integer in milliseconds since the epoch');
    }
    if (signal !== undefined && (typeof signal?.addEventListener !== 'function' || typeof signal?.removeEventListener !== 'function')) {
      throw new TypeError('prompt signal must be an AbortSignal');
    }
    const rerun = [];
    if (recovery && onAmbiguous && !signal?.aborted) {
      decidingRecovery = true;
      try {
        for (const call of runningCalls) {
          let input;
          try { input = JSON.parse(call.arguments); } catch { input = call.arguments; }
          if (onAmbiguous({ executionId: call.id, name: call.name, input }) === 'rerun') rerun.push(call.id);
          if (signal?.aborted) break;
        }
      } finally { decidingRecovery = false; }
      checkIdle();
    }
    let yieldRequest, iteratorTaken = false, submitted = false;
    let eventController;
    const events = new ReadableStream({ start(controller) { eventController = controller; } });
    const controller = new AbortController();
    let bufferedBytes = 0, bufferedEvents = 0, discardedBytes = 0;
    let resumeOutput, pressureReported = false;
    controller.signal.addEventListener('abort', () => resumeOutput?.(), { once: true });
    const sentSteers = new Map();
    async function push(event, size) {
      if (event.type === 'user_message') sentSteers.delete(event.id);
      while (!controller.signal.aborted && bufferedEvents &&
             (bufferedEvents >= 256 || bufferedBytes + size > 1024 * 1024)) {
        const room = new Promise(resolve => { resumeOutput = resolve; });
        if (!pressureReported) {
          pressureReported = true;
          emit('output.backpressure', { bufferedBytes, bufferedEvents });
        }
        await room;
        resumeOutput = undefined;
      }
      if (controller.signal.aborted) {
        discardedBytes += size;
        return;
      }
      bufferedEvents++;
      bufferedBytes += size;
      eventController.enqueue({ event, size });
    }
    const turn = { id: turnId, firstProgress: true, recovery, cancel, placedInputs: followUp ? [turnId] : [], push, tools: new Map(), permissions: new Map(), controller };
    function cancel({ reason } = {}) {
      if (reason !== undefined && reason !== 'handoff') throw new TypeError('invalid cancellation reason');
      if (active !== turn || controller.signal.aborted || ended) return;
      handedOff = reason === 'handoff';
      if (handedOff) rejectWaiting(new Error('gx engine handed off its session'));
      controller.abort();
      if (submitted) send({ method: 'session/cancel', params: { sessionId, _meta: { fx: { handoff: handedOff } } } });
    }
    let result, promptReady;
    const pendingSteers = new Map();
    let pendingSteerBytes = 0;
    if (alreadyEnded || signal?.aborted) {
      controller.abort();
      eventController.close();
      result = Promise.resolve({ stopReason: alreadyEnded ? 'end_turn' : 'cancelled', usage: {} });
    } else {
      active = turn;
      if (identity) { identity.attempt = 0; identity.signal = controller.signal; }
      signal?.addEventListener('abort', cancel, { once: true });
      function submit(prepared, markReady) {
        const images = [];
        const prompt = imageBatches ? prepared.map(block => {
          if (block.type !== 'image' || block.data === undefined) return block;
          const {data, _meta, ...image} = block;
          const attachment = attachmentIds ? nextAttachmentId : images.length;
          if (attachmentIds) nextAttachmentId = attachment === 0x7fffffff ? 1 : attachment + 1;
          images.push({data, attachment});
          return {...image, _meta:{fx:{..._meta?.fx, attachment}}};
        }) : prepared;
        const params = { sessionId, prompt, _meta: { fx: { turnId, continueRecovery: recovery, ...(afterCutoff && { afterCutoff }), ...(rerun.length && { rerun }), ...(journal && { journal: true }), followUp, yieldAt } } };
        // The acp.send observer can cancel before the frame reaches the core.
        return request('session/prompt', params, () => !controller.signal.aborted, () => {
          submitted = true;
          markReady?.(true);
        }, images);
      }
      let reply;
      if (blocks.some(b => b.type === 'image' && b.data !== undefined && (resizeImage || writeCheckpointImage || (typeof b.data !== 'string' && !ArrayBuffer.isView(b.data))))) {
        let markReady;
        promptReady = new Promise(resolve => { markReady = resolve; });
        reply = Promise.resolve().then(() => preparePromptImages(blocks, controller.signal, resizeImage, writeCheckpointImage, {binary:imageBatches})).then(prepared => {
          if (coreFailure) throw coreFailure;
          if (!prepared || controller.signal.aborted) return { stopReason: 'cancelled' };
          return submit(prepared, markReady);
        });
        // Release queued controls after submission or failed preparation.
        reply = reply.then(value => {
          markReady(false);
          return value;
        }, error => {
          markReady(error);
          throw error;
        });
      } else {
        reply = submit(blocks);
      }
      result = reply
        .then(async reply => {
          if (journal) await journal.settled();
          return turnResult(reply, controller.signal.aborted);
        })
        .catch(error => {
          if (journalFailure) journalFailureReported = true;
          throw journalFailure ?? error;
        })
        .finally(() => {
          active = undefined;
          if (identity) identity.signal = undefined;
          if (discardedBytes) emit('output.discarded', { reason: 'cancelled', bytes: discardedBytes });
          signal?.removeEventListener('abort', cancel);
          controller.abort();
          eventController.close();
          maybeCheckpoint();
          advance();
        });
      turn.result = result;
      result.catch(() => {});
    }
    return {
      id: turnId, cancel, result,
      [durableEngine]: {
        async endForSteer() {
          if (promptReady) await promptReady;
          if (active === turn && submitted && !controller.signal.aborted) {
            await request('libfx/handoff', { sessionId });
          }
        },
      },
      yield() {
        if (active !== turn || controller.signal.aborted) return Promise.resolve();
        const ask = () => active === turn && !controller.signal.aborted && submitted
          ? request('libfx/yield', { sessionId }).then(() => undefined) : undefined;
        yieldRequest ??= promptReady ? promptReady.then(ask) : Promise.resolve(ask());
        return yieldRequest;
      },
      steer(input, id = 'in_' + crypto.randomUUID()) {
        if (!validInputId(id)) throw new TypeError("steer id must be 1 to 128 letters, digits, '.', '_' or '-'");
        const text = steeringText(input);
        const accepted = (async () => {
          if (active !== turn || controller.signal.aborted) throw new Error('no prompt is running');
          if (promptReady && !submitted) {
            const bytes = byteLength(text);
            if (pendingSteers.has(id)) throw new Error('duplicate steering ID');
            if (pendingSteers.size >= 64 || pendingSteerBytes + bytes > 1024 * 1024) throw new Error('steering queue is full');
            const entry = { withdrawn: false };
            pendingSteers.set(id, entry);
            pendingSteerBytes += bytes;
            const written = await promptReady;
            pendingSteers.delete(id);
            pendingSteerBytes -= bytes;
            if (coreFailure) throw coreFailure;
            if (written instanceof Error) throw written;
            if (written !== true || controller.signal.aborted) throw new Error('no prompt is running');
            if (entry.withdrawn) return { id, withdrawn: true };
          }
          if (sentSteers.has(id)) throw new Error('duplicate steering ID');
          const receipt = request('libfx/steer', { sessionId, text, id, deferInterrupt:true }).then(async result => {
            if (journal) await appendJournal('input_accepted', { id, text, kind: 'steer' });
            // Let the caller cancel or withdraw after acceptance before we
            // interrupt an in-flight model response to place this input.
            if (result.interruptPending) {
              setTimeout(() => {
                if (active !== turn || controller.signal.aborted || ended) return;
                request('libfx/interrupt_steer', { sessionId, id }).catch(fail);
              }, 0);
              return { id };
            }
            return result;
          });
          sentSteers.set(id, receipt);
          try {
            return await receipt;
          } catch (error) {
            if (sentSteers.get(id) === receipt) sentSteers.delete(id);
            throw error;
          }
        })();
        return Object.assign(accepted, { id });
      },
      async withdraw(id) {
        if (active !== turn || controller.signal.aborted) return 'already_placed';
        const pending = pendingSteers.get(id);
        if (pending) {
          pending.withdrawn = true;
          return 'withdrawn';
        }
        const receipt = sentSteers.get(id);
        if (!receipt) return 'already_placed';
        // Let the core withdraw the steer while its acceptance is still in flight.
        const reply = await request('libfx/withdraw', { sessionId, id });
        if (sentSteers.get(id) === receipt) sentSteers.delete(id);
        if (journal && reply.result === 'withdrawn') {
          // The acceptance is already queued. Queue the withdrawal before
          // a terminal frame can overtake a slow persistence write.
          await Promise.all([receipt, appendJournal('input_withdrawn', { id })]);
        }
        return reply.result;
      },
      [Symbol.asyncIterator]() {
        if (iteratorTaken) throw new Error('a turn has only one event consumer');
        iteratorTaken = true;
        const reader = events.getReader();
        let finished = false;
        return {
          [Symbol.asyncIterator]() { return this; },
          async next() {
            if (finished) return { done: true };
            const item = await reader.read();
            if (item.done) {
              await result;
              return { done: true };
            }
            bufferedEvents--;
            bufferedBytes -= item.value.size;
            resumeOutput?.();
            return { done: false, value: item.value.event };
          },
          async return(value) {
            finished = true;
            cancel();
            return { done: true, value };
          },
          async throw(reason) {
            finished = true;
            cancel();
            throw reason;
          },
        };
      },
    };
  }
  function checkpoint() {
    const previous = checkpointTail;
    let release;
    const slot = new Promise(resolve => { release = resolve; });
    checkpointTail = slot;
    const run = previous ? previous.then(takeCheckpoint) : takeCheckpoint();
    function finish() {
      if (checkpointTail === slot) checkpointTail = undefined;
      release();
    }
    run.then(finish, finish);
    return run;
  }
  async function takeCheckpoint() {
    checkIdle('cannot checkpoint while a prompt is active');
    const result = await request('libfx/checkpoint', { sessionId, checkpointMeta, ...(writeCheckpointImage && { namedImages: true }) });
    return fromBase64(result.checkpoint);
  }
  return { sessionId, prompt, resume, followUp, checkpoint, close, [durableEngine]: {
    get openTurn() { return resumable ? { id: savedTurnId, calls: runningCalls } : null; },
    get exited() { return ended; },
    settled: () => journal.settled(),
    async saveCheckpoint() {
      await checkpointing;
      await saveJournalCheckpoint(0);
    },
  } };
}
