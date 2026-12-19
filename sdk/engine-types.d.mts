import type { GxObserve, GxToolObservation } from './observation.mjs';
import type { Persistence } from './memory-persistence.mjs';

type JournalInput = ArrayBuffer | ArrayBufferView | { cursor: string; data: ArrayBuffer | ArrayBufferView };
type ModelTuning = { effort?: string; fast?: boolean; ultrafast?: boolean };
export type GxModelChoice = string | ({ id: string } & ModelTuning);
type ModelOptions =
  | ({ model?: string } & ModelTuning)
  | { model: Exclude<GxModelChoice, string>; effort?: never; fast?: never; ultrafast?: never };

import type { CredentialRequest, ProviderCredentials } from './subscription.mjs';
export interface GxCredentialOptions {
  credentials?(request: CredentialRequest): ProviderCredentials | { apiKey: string } | Promise<ProviderCredentials | { apiKey: string }>;
  onCredentials?(credentials: ProviderCredentials, request: CredentialRequest): void | Promise<void>;
  refreshLock?(request: CredentialRequest, refresh: () => Promise<void>): void | Promise<void>;
}

type GatewayEntry = { readonly id: string; readonly [key: string]: unknown };
export interface GxGatewayOptions {
  /** Answer Gateway model discovery locally. */
  modelCatalog?: readonly GatewayEntry[] | { readonly data: readonly GatewayEntry[] };
  /** Trusted Gateway generation endpoint or explicit loopback HTTP URL. */
  gatewayChatUrl?: string;
}

export type GxCoreOptions = ModelOptions & GxCredentialOptions & GxGatewayOptions & {
  workspace: string;
  stateDir: string;
  provider?: 'chat' | 'gateway' | 'codex' | 'google' | 'grok' | Parameters<typeof import('./custom-provider.mjs').customProviderDefinition>[0];
  nativeAddon?: string | URL | object;
  fetch?: import('./wasm.mjs').GxWasmOptions['fetch'];
  readCheckpointImage?(sha256: string): ArrayBuffer | ArrayBufferView | null | undefined |
    Promise<ArrayBuffer | ArrayBufferView | null | undefined>;
  baseURL?: string;
  apiKey?: string;
  systemPrompt?: string;
  permissionMode?: 'ask' | 'auto' | 'full-access';
}

export interface GxCheckpointMeta { libfxVersion: string; toolSchemaHash: string; model: string }

export interface GxResizedImage { bytes: ArrayBuffer | ArrayBufferView; mimeType: string }

export interface GxToolExecution {
  signal: AbortSignal;
  executionId: string;
  sessionId: string;
  context?: unknown;
  observation?: GxToolObservation;
}

export type GxToolImage =
  | { type: 'image'; mimeType: string; data: string; sourceRef?: string }
  | { type: 'image'; mimeType: string; data?: undefined; sourceRef: string };

export interface GxToolResult {
  type: 'libfx.tool-result';
  text: string;
  images: readonly GxToolImage[];
  isError?: boolean;
}

export type GxHostTool =
  | { description: string; inputSchema: Record<string, unknown>; writes?: boolean; idempotent?: boolean;
      providerExecuted?: false; execute(input: any, execution: GxToolExecution): unknown }
  | { providerExecuted: true; execute?: never };

type NodeOptions<T> = T extends unknown ? Omit<T, 'nativeAddon'> & import('./node.mjs').GxBackendOptions : never;
export type GxTransportEvent = { timestamp: number; attempt: number } & (
  | { type: 'transport.start'; method: string; endpoint: string; model: string }
  | { type: 'transport.response'; status: number; elapsedMs: number; requestId: string | null; generationId: string | null; model: string; provider: string | null }
  | { type: 'transport.activity'; chunkBytes: number; totalBytes: number }
  | { type: 'transport.error'; elapsedMs: number; error: string }
  | { type: 'transport.retry'; nextAttempt: number; elapsedMs: number; error: string }
);

export type GxEngineOptions = NodeOptions<GxCoreOptions> & {
  observe?: GxObserve;
  /** @deprecated Use observe. */
  hooks?: GxObserve;
  persistence?: Persistence;
  checkpointAfterBytes?: number;
  instructions?: string | readonly string[];
  tools?: readonly (GxHostTool & { name: string })[] | Record<string, GxHostTool & { name?: string }>;
  toolContext?: unknown;
  writeCheckpointImage?(sha256: string, pixels: Uint8Array): void | Promise<void>;
  resizeImage?(image: { bytes: Uint8Array; mimeType: string }): GxResizedImage | Promise<GxResizedImage>;
  sessionId?: string;
  checkpoint?: ArrayBuffer | ArrayBufferView;
  journalRecords?: Iterable<JournalInput> | AsyncIterable<JournalInput>;
  journalSnapshot?: ArrayBuffer | ArrayBufferView;
  onEvent?(event: GxTransportEvent | { type: 'runtime.start' | 'runtime.ready' | 'acp.send' | 'acp.receive'; timestamp: number; message?: unknown } | { type: 'runtime.exit'; timestamp: number; code: number } | { type: 'output.backpressure'; timestamp: number; bufferedBytes: number; bufferedEvents: number } | { type: 'output.discarded'; timestamp: number; reason: 'cancelled'; bytes: number } | { type: 'journal.open'; timestamp: number; events: number; checkpoint: boolean; turns: number | undefined; resumable: boolean } | { type: 'journal.append'; timestamp: number; events: number; barrier: boolean } | { type: 'journal.error'; timestamp: number; error: string } | { type: 'checkpoint.save'; timestamp: number; through: string; bytes: number } | { type: 'checkpoint.error'; timestamp: number; error: string; message: string } | { type: 'checkpoint.mismatch'; timestamp: number; sessionId: string; changed: (keyof GxCheckpointMeta)[]; saved: GxCheckpointMeta; current: GxCheckpointMeta }): void;
  confirm?(params: {
    sessionId: string;
    toolCall: { toolCallId: string; title: string; [key: string]: unknown };
    options: { optionId: string; name: string; kind: string }[];
  }, signal: AbortSignal): boolean | string | Promise<boolean | string>;
}

export type GxTurnEvent =
  | { type: 'text_delta' | 'reasoning_delta'; delta: string }
  | { type: 'user_message'; text: string; id?: string }
  | { type: 'tool_start'; id: string; name: string; input?: unknown; inputTruncated?: undefined; inputPreview?: undefined }
  | { type: 'tool_start'; id: string; name: string; input?: undefined; inputTruncated: true; inputPreview: string }
  | { type: 'tool_end'; id: string; name: string; content?: string; isError: boolean };

export type GxStopReason = 'end_turn' | 'max_output_tokens' | 'max_model_turns' | 'refused' | 'cancelled' | 'yielded';
export interface GxUsage {
  inputTokens?: number;
  outputTokens?: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
  reasoningTokens?: number;
}

export interface GxTurn extends AsyncIterable<GxTurnEvent> {
  readonly id: string | null;
  result: Promise<{ stopReason: GxStopReason; usage: GxUsage }>;
  yield(): Promise<void>;
  steer(input: string | readonly { type: 'text'; text: string }[], id?: string): Promise<{ id: string; withdrawn?: true }> & { readonly id: string };
  withdraw(id: string): Promise<'withdrawn' | 'already_placed'>;
  cancel(options?: { reason?: 'handoff' }): void;
}

export type GxOnAmbiguous = (call: { executionId: string; name: string; input: unknown }) => 'rerun' | void;

export type GxPromptBlock =
  | { type: 'text'; text: string }
  | { type: 'resource'; uri: string; text?: string }
  | { type: 'resource'; resource: { uri: string; text?: string } }
  | { type: 'image'; mimeType: string; data: string | ArrayBuffer | ArrayBufferView; sourceRef?: string }
  | { type: 'image'; mimeType?: string; data: Blob; sourceRef?: string }
  | { type: 'image'; mimeType: string; sourceRef: string; data?: undefined };

export interface GxEngine {
  readonly sessionId: string;
  prompt(input: string | readonly GxPromptBlock[], options?: { signal?: AbortSignal; turnId?: string; yieldAt?: number; onAmbiguous?: GxOnAmbiguous }): GxTurn;
  followUp(input: string | readonly { type: 'text'; text: string }[]): Promise<GxTurn> & {
    readonly id: string;
    readonly accepted: Promise<{ id: string }>;
  };
  resume(options?: { signal?: AbortSignal; yieldAt?: number; onAmbiguous?: GxOnAmbiguous }): GxTurn | null;
  checkpoint(): Promise<Uint8Array>;
  close(): Promise<void>;
}

type DurableHostTool = Extract<GxHostTool, { providerExecuted: true }>
  | (Exclude<GxHostTool, { providerExecuted: true }> & { idempotent: boolean });
export type GxAgentOptions = ModelOptions & Omit<GxEngineOptions, 'tools' | 'onEvent' | 'sessionId' | 'persistence' | 'journalRecords' | 'journalSnapshot' | 'toolContext' | 'checkpointAfterBytes'> & {
  tools?: readonly (DurableHostTool & { name: string })[] | Record<string, DurableHostTool & { name?: string }>;
  onEvent?(event: { type: string; timestamp: number; [field: string]: unknown }): void;
  name?: string;
  durability?: import('./durable.mjs').Durability;
  handOffOnSigterm?: boolean | { within?: number };
};
