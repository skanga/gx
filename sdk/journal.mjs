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
        for (const r of results) r.data = null;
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
  return Object.assign(new RangeError('journal records are too large'), { code: 'FX_JOURNAL_TOO_LARGE' });
}
