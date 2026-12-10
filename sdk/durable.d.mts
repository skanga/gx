declare const durabilityBrand: unique symbol;
export interface Durability { readonly [durabilityBrand]: true }
export function memory(options?: { maxDurationMs?: number; reserveMs?: number }): Durability;
export function wakeHandler(): (request: Request) => Promise<Response>;

type MaybePromise<T> = T | Promise<T>;
type Mark = Record<string, string | boolean>;
type Event = { type: string; [field: string]: unknown };
type Result = { stopReason: string; usage?: Record<string, number>; error?: { name: string; message: string } };

export interface HarnessStore {
  load(): Promise<{
    journal: { cursor: string; data: Uint8Array }[];
    head: string | null;
    checkpoint?: { through: string; data: Uint8Array };
  }>;
  append(record: { idempotencyKey: string; data: Uint8Array; marks: Mark[] }): Promise<{ cursor: string }>;
  saveCheckpoint(snapshot: { through: string; data: Uint8Array }): Promise<void>;
}

export interface HarnessTurn extends AsyncIterable<Event> {
  readonly result: Promise<Result>;
  steer(text: string, id: string): MaybePromise<unknown>;
  cancel(options?: { reason?: string }): void;
  yield?(): MaybePromise<unknown>;
  endForSteer?(): MaybePromise<unknown>;
}

export interface HarnessSession<Input> {
  readonly openTurn: { id: string; calls?: unknown[] } | null;
  prompt(input: Input, options: { turnId: string; yieldAt?: number }): HarnessTurn;
  resume(options: { yieldAt?: number; rerun?: boolean; afterCutoff?: boolean }): HarnessTurn;
  settled(): MaybePromise<void>;
  saveCheckpoint(): MaybePromise<void>;
  exportCheckpoint(): MaybePromise<Uint8Array>;
  close(): MaybePromise<void>;
}

export interface DurableTurn extends AsyncIterable<Event> {
  readonly messageId: string | null;
  readonly accepted: Promise<{ messageId: string; sessionId: string }>;
  readonly readable: ReadableStream<Uint8Array>;
  readonly result: Promise<Result & { messageId?: string; epoch?: number; repeated?: true }>;
}
type PromptOptions = { messageId?: string; signal?: AbortSignal };
export interface DurableSession<Input> {
  readonly id: string | null;
  prompt(input: Input, options?: PromptOptions): DurableTurn & { messageId: string };
  resume(): DurableTurn;
  stream(cursor?: number): ReadableStream<Uint8Array>;
  steer(input: Input, options?: { messageId?: string }): Promise<{ messageId: string }>;
  cancel(): Promise<void>;
  checkpoint(): Promise<Uint8Array>;
}
export interface DurableAgent<Input, Settings> {
  readonly name: string;
  readonly sessionId: string | null;
  session(id?: string, options?: Settings): DurableSession<Input>;
  newSessionId(): Promise<string>;
  prompt(input: Input, options?: PromptOptions): DurableTurn & { messageId: string };
  checkpoint(): Promise<Uint8Array>;
  wakeHandler: typeof wakeHandler;
  handOff(options?: { within?: number }): Promise<void>;
  close(): Promise<void>;
}
export function createDurableAgentFactory<Input = string, Options = Record<string, unknown>, Settings = Record<string, unknown>>(
  config: {
    harness(options: Options): {
      seed?: Uint8Array;
      checkPrompt?(input: Input): void;
      settings?(settings: Settings): unknown;
      open(options: {
        sessionId: string; store: HarnessStore; context: unknown; settings?: unknown;
        durability: Durability; ready?: Promise<boolean>;
      }): MaybePromise<HarnessSession<Input>>;
    };
    defaultDurability(): MaybePromise<Durability>;
    defaultShared?: boolean; name?: string; label?: string;
  }
): (options?: Options & { durability?: Durability; name?: string; onEvent?(event: Event): void }) => DurableAgent<Input, Settings>;
