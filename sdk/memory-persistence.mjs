export class FxFencedError extends Error {
  name = 'FxFencedError';
  code = 'FX_FENCED';
}

export class FxJournalVersionError extends Error {
  name = 'FxJournalVersionError';
  code = 'FX_JOURNAL_VERSION';
}

export function journalBytes(value) {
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
      records.push({ cursor, idempotencyKey, data: journalBytes(data).slice() });
      return { cursor };
    },
    async saveCheckpoint({ through, data }) {
      checkpoint = { through, data: journalBytes(data).slice() };
    },
  };
}
