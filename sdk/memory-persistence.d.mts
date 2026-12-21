export class FxJournalVersionError extends Error { readonly code: 'FX_JOURNAL_VERSION' }

export class FxFencedError extends Error { readonly code: 'FX_FENCED' }

export interface JournalRecord { cursor: string; data: Uint8Array }
export interface Persistence {
  load(): Promise<{ checkpoint?: { through: string; data: ArrayBuffer | ArrayBufferView }; journal?: Iterable<JournalRecord> | AsyncIterable<JournalRecord>; head?: string | null }>;
  append(input: { expected: string | null; idempotencyKey: string; data: Uint8Array; barrier: boolean; marks?: Record<string, string | boolean>[] }): Promise<{ cursor: string }>;
  saveCheckpoint?(input: { through: string; data: Uint8Array }): Promise<void>;
  marks?: boolean;
}
export interface MemoryPersistence extends Persistence {
  readonly records: (JournalRecord & { idempotencyKey: string })[];
  readonly checkpoint: { through: string; data: Uint8Array } | null;
  load(): Promise<{ checkpoint?: { through: string; data: Uint8Array }; journal: JournalRecord[] }>;
  append(input: { expected: string | null; idempotencyKey: string; data: Uint8Array; barrier: boolean }): Promise<{ cursor: string }>;
  saveCheckpoint(input: { through: string; data: Uint8Array }): Promise<void>;
}
export function createMemoryPersistence(): MemoryPersistence;
