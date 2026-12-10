import { createHash, randomUUID } from 'node:crypto';

export class FxFencedError extends Error {
  name = 'FxFencedError';
  code = 'FX_FENCED';
}

export class FxJournalVersionError extends Error {
  name = 'FxJournalVersionError';
  code = 'FX_JOURNAL_VERSION';
}

function bytes(value) {
  if (value instanceof ArrayBuffer) return new Uint8Array(value);
  if (ArrayBuffer.isView(value)) return new Uint8Array(value.buffer, value.byteOffset, value.byteLength);
  throw new TypeError('expected journal bytes');
}

export function createMemoryPersistence() {
  const records = [];
  let checkpoint = null;
  return {
    records,
    get checkpoint() { return checkpoint; },
    async load() {
      const start = checkpoint ? records.findIndex(record => record.cursor === checkpoint.through) + 1 : 0;
      const journal = records.slice(start).map(({ cursor, data }) => ({ cursor, data: data.slice() }));
      return checkpoint ? { checkpoint: { through: checkpoint.through, data: checkpoint.data.slice() }, journal } : { journal };
    },
    async append({ expected, idempotencyKey, data }) {
      const prior = records.find(record => record.idempotencyKey === idempotencyKey);
      if (prior) return { cursor: prior.cursor };
      const head = records.at(-1)?.cursor ?? null;
      if (expected !== head) throw new FxFencedError(`another writer appended to the session: expected ${expected}, head ${head}`);
      const cursor = String(records.length + 1);
      records.push({ cursor, idempotencyKey, data: bytes(data).slice() });
      return { cursor };
    },
    async saveCheckpoint({ through, data }) {
      checkpoint = { through, data: bytes(data).slice() };
    },
  };
}

const format = 'libfx-journal-v1';
const decoder = new TextDecoder('utf-8', { fatal: true });

function invalid(cause) {
  return Object.assign(new Error('Invalid libfx journal', { cause }), { code: 'FX_JOURNAL_INVALID' });
}

function decodeRecord(raw) {
  let record;
  try { record = JSON.parse(decoder.decode(raw)); } catch (cause) { throw invalid(cause); }
  if (record?.format !== format) {
    if (/^libfx-journal-v\d+$/.test(record?.format)) throw new FxJournalVersionError('journal was written by a newer fx');
    throw invalid();
  }
  if (!Array.isArray(record.events)) throw invalid();
  return record.events;
}

// Discard superseded payloads while reading paginated stores. Keep the event
// envelopes so the core can still check turn ordering and progress chains.
export async function encodeRestoreRecords(source, snapshot) {
  if (!source || !(source[Symbol.iterator] || source[Symbol.asyncIterator])) throw new TypeError('journalRecords must be iterable');
  let covered = 0;
  if (snapshot !== undefined) {
    const header = bytes(snapshot);
    if (header.length < 13 || Buffer.from(header.subarray(0, 4)).toString() !== 'FXSN') throw invalid();
    covered = Number(new DataView(header.buffer, header.byteOffset, header.byteLength).getBigUint64(5, true));
  }
  const events = [];
  let envelopeBytes = 0;
  let progress = [], results = [];
  for await (const item of source) {
    let value = item;
    if (item && typeof item === 'object' && 'cursor' in item) {
      if (typeof item.cursor !== 'string' || !item.cursor.length || item.cursor.length > 1024) throw new TypeError('invalid journal cursor');
      value = item.data;
    }
    for (const e of decodeRecord(bytes(value))) {
      if (Number.isSafeInteger(e?.seq) && e.seq <= covered && snapshot !== undefined) continue;
      const closes = e?.type === 'turn_committed' || e?.type === 'turn_progress_cleared';
      if (closes || e?.type === 'turn_progress') {
        for (const r of results) {
          // The Go replay reader still needs the identity when compaction
          // removes the step that had answered this intent.
          if (typeof r.data?.id === 'string') r.answeredId = r.data.id;
          r.data = null;
        }
        results = [];
        if (closes || e.base === undefined) {
          for (const p of progress) p.data = null;
          progress = [];
        }
      }
      if (e?.type === 'turn_progress') progress.push(e);
      if (e?.type === 'tool_result') results.push(e);
      events.push(e);
      // Even dropping every payload cannot shrink the event envelopes.
      if (!e || typeof e !== 'object' || Array.isArray(e)) throw invalid();
      const {data, ...envelope} = e;
      envelopeBytes += Buffer.byteLength(JSON.stringify(envelope)) + 1;
      if (envelopeBytes > 4 * 1024 * 1024) throw tooLarge();
    }
  }
  if (!events.length) return [];
  const record = Buffer.from(JSON.stringify({ format, events }));
  if (record.length > 4 * 1024 * 1024) throw tooLarge();
  return [record.toString('base64')];
}

function tooLarge() {
  return Object.assign(new RangeError('libfx journal is too large'), { code: 'FX_JOURNAL_TOO_LARGE' });
}

function namesImage(images) {
  return images?.some(image => image.inline_ref || image.dropped);
}

function turnVersion(turn) {
  const execution = turn?.execution;
  if (execution?.schema_version >= 11) return 4;
  if (namesImage(turn?.user?.images)) return 3;
  for (const step of execution?.tool_steps ?? []) {
    if (step.tool_results?.some(result => namesImage(result.tool_images))) return 3;
  }
  return 1;
}

function eventVersion(type, data) {
  switch (type) {
    case 'history_replaced': return data.reduce((version, turn) => Math.max(version, turnVersion(turn)), 1);
    case 'turn_progress':
    case 'turn_committed': return turnVersion(data);
    case 'tool_result': return namesImage(data.images) ? 3 : 2;
    case 'turn_resumed': return 5;
    default: return 1;
  }
}

// Fingerprint only the fields omitted by an fx progress delta. Result
// timestamps may be regenerated while rebuilding the same tool step.
const progressLists = ['tool_steps', 'files', 'steering'];

function fingerprint(value) {
  return createHash('sha256').update(JSON.stringify(value)).digest('base64');
}

function progressBase(progress) {
  if (progress.user == null || !progressLists.every(key => Array.isArray(progress.execution?.[key]))) return;
  return {
    user: fingerprint(progress.user),
    tool_steps: progress.execution.tool_steps.map(step => fingerprint({
      ...step, tool_results: step.tool_results?.map(result => ({...result, created_at_ms: 0})),
    })),
    files: progress.execution.files.map(fingerprint),
    steering: progress.execution.steering.map(fingerprint),
  };
}

function incrementalProgress(progress, current, previous) {
  if (!current || !previous || current.user !== previous.user) return;
  const execution = {...progress.execution};
  for (const key of progressLists) {
    if (previous[key].some((hash, index) => hash !== current[key][index])) return;
    execution[key] = execution[key].slice(previous[key].length);
  }
  const {user, ...delta} = progress;
  return {...delta, execution};
}

// Keep the snapshot independent of buffers an asynchronous store may reuse.
export function copyJournalSnapshot(value) {
  const data = bytes(value);
  if (data.byteLength > 4 * 1024 * 1024) throw tooLarge();
  return data.slice();
}

// Load the host's cursor independently of the engine's event sequence. Host
// cursors can name non-journal entries and need not be numbers.
export async function openJournal(store, onAppend, onCommit) {
  if (store?.saveCheckpoint !== undefined && typeof store.saveCheckpoint !== 'function') throw new TypeError('saveCheckpoint must be a function');
  if (typeof store?.load !== 'function' || typeof store?.append !== 'function') throw new TypeError('persistence requires load and append');
  const saved = await store.load();
  if (!saved || typeof saved !== 'object') throw new TypeError('invalid persistence load result');
  let snapshot;
  const validCursor = value => typeof value === 'string' && value.length > 0 && value.length <= 1024;
  let head = saved.checkpoint?.through ?? null;
  if (saved.checkpoint != null) {
    if (!validCursor(head)) throw new TypeError('invalid persistence checkpoint cursor');
    snapshot = copyJournalSnapshot(saved.checkpoint.data);
  }
  let tailBytes = 0;
  async function* pages() {
    for await (const record of saved.journal ?? []) {
      if (!validCursor(record?.cursor)) throw new TypeError('invalid journal cursor');
      tailBytes += bytes(record.data).byteLength;
      head = record.cursor;
      yield record;
    }
  }
  const records = await encodeRestoreRecords(pages(), snapshot);
  if (saved.head !== undefined) {
    if (saved.head !== null && !validCursor(saved.head)) throw new TypeError('invalid persistence head');
    head = saved.head;
  }
  const header = snapshot === undefined ? null : bytes(snapshot);
  if (header && header.length < 22) throw invalid();
  const view = header && new DataView(header.buffer, header.byteOffset, header.byteLength);
  let seq = view ? Number(view.getBigUint64(5, true)) : 0;
  let turn = view ? Number(view.getBigUint64(13, true)) : 1;
  let eventCount = 0;
  for (const encoded of records) {
    for (const event of decodeRecord(Buffer.from(encoded, 'base64'))) {
      eventCount++;
      seq = event.seq;
      turn = event.turn + Number(event.type === 'turn_committed');
    }
  }
  const writer = randomUUID();
  const wantsMarks = store.marks === true || store[Symbol.for('libfx.journalMarks')] === true;
  let chain = Promise.resolve();
  let boundary, lastClosedId, journalModel, previousProgress;
  let pending = [], failure;
  function prepare({type, data, extra, turnId}) {
    // The old open turn and the new summary cover some of the same tool
    // calls. Replace both in one host write so every durable cursor is resumable.
    const events = [];
    if (type === 'compacted_progress') {
      events.push({ v: eventVersion('history_replaced', data.history), seq: seq + 1, turn, type: 'history_replaced', data: data.history });
      type = 'turn_progress';
      data = data.progress;
    }
    const event = { v: eventVersion(type, data), seq: seq + events.length + 1, turn, type, ...extra };
    if (data != null) event.data = data;
    let current;
    if (type === 'turn_progress') {
      current = progressBase(data);
      const delta = events.length === 0 && incrementalProgress(data, current, previousProgress);
      if (delta) {
        event.data = delta;
        event.v = Math.max(2, turnVersion(delta));
        event.base = previousProgress.seq;
        event.steps = data.execution.tool_steps.length;
      }
      const model = data.route_model ?? data.authority?.model;
      if (model) event.model = model;
    }
    events.push(event);
    const marks = [];
    if (event.turnId) marks.push({ start: event.turnId });
    for (const id of event.inputs ?? []) marks.push({ placed: id });
    if (type === 'turn_progress') marks.push({ step: data.execution.tool_steps.length + ':' + data.tool_state });
    if (type === 'turn_committed' || type === 'turn_progress_cleared') marks.push({ end: true });
    if (type === 'turn_yielded') marks.push({ yield: true });
    if (type === 'input_accepted') marks.push({ accepted: data.id });
    if (type === 'input_withdrawn') marks.push({ withdrawn: data.id });
    seq = event.seq;
    if (type === 'turn_progress') {
      previousProgress = current && {...current, seq};
      journalModel = event.model;
    }
    if (type === 'turn_committed' || type === 'turn_progress_cleared' || type === 'history_replaced') previousProgress = undefined;
    if (type === 'turn_committed' || type === 'turn_progress_cleared') lastClosedId = turnId ?? '';
    if (type === 'turn_committed') turn++;
    boundary = ['turn_committed', 'turn_progress_cleared', 'turn_yielded'].includes(type) ? type : undefined;
    return {events, marks};
  }

  async function storeRecord(encoded, marks, firstSeq, count, barrier) {
    const payload = Buffer.from(recordPrefix + encoded.join(',') + ']}');
    onAppend?.({events:count, barrier});
    const result = await store.append({expected:head, idempotencyKey:writer + ':' + firstSeq, data:payload, barrier, ...(wantsMarks && {marks})});
    if (!validCursor(result?.cursor)) throw new TypeError('invalid persistence append cursor');
    head = result.cursor;
    onCommit?.({cursor: head, firstSeq, lastSeq: firstSeq + count - 1, eventCount: count});
    tailBytes += payload.byteLength;
  }

  // While a store write is outstanding, collect later events in order.
  // Keep an active compaction's two events together across size splits.
  const recordPrefix = '{"format":"' + format + '","events":[';
  const overhead = Buffer.byteLength(recordPrefix) + 2;
  async function flush(batch) {
    let encoded = [], marks = [], size = overhead, count = 0, barrier = false, firstSeq;
    for (const entry of batch) {
      const part = prepare(entry);
      const json = part.events.map(event => JSON.stringify(event)).join(',');
      const bytes = Buffer.byteLength(json);
      if (overhead + bytes > 4 * 1024 * 1024) throw tooLarge();
      if (encoded.length && size + 1 + bytes > 4 * 1024 * 1024) {
        await storeRecord(encoded, marks, firstSeq, count, barrier);
        encoded = [];
        marks = [];
        size = overhead;
        count = 0;
        barrier = false;
      }
      if (!encoded.length) firstSeq = part.events[0].seq;
      size += bytes + Number(encoded.length > 0);
      encoded.push(json);
      count += part.events.length;
      marks.push(...part.marks);
      barrier ||= entry.barrier;
    }
    await storeRecord(encoded, marks, firstSeq, count, barrier);
  }
  return {
    snapshot, records, eventCount, loaded: {cursor: head, lastSeq: seq},
    settled: () => chain,
    async checkpoint(threshold, capture) {
      const settled = chain;
      await settled;
      if (chain !== settled || !boundary || !store.saveCheckpoint || !tailBytes || tailBytes < threshold) return;
      const covered = tailBytes;
      const through = head;
      // A resumed reader starts from the snapshot without the folded progress.
      if (boundary === 'turn_yielded') previousProgress = undefined;
      const data = await capture({ journalSeq: seq, journalTurn: turn, yielded: boundary === 'turn_yielded', journalModel, lastTurnId: lastClosedId });
      if (!data) return;
      await store.saveCheckpoint({ through, data });
      tailBytes -= covered;
      return { through, bytes: data.byteLength };
    },
    append(type, data, extra = {}, turnId, barrier = true) {
      if (failure) return chain;
      pending.push({type, data, extra, turnId, barrier});
      if (pending.length === 1) {
        chain = chain.then(async () => {
          const batch = pending;
          pending = [];
          await flush(batch);
        }).catch(error => {
          pending = [];
          failure ??= Object.assign(new Error('libfx journal append failed', {cause: error}), {code: 'FX_JOURNAL_APPEND_FAILED'});
          throw failure;
        });
      }
      return chain;
    },
  };
}
