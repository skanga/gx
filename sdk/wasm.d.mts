export { createGxEngine, createGxTerminal } from './browser.mjs';
export { gxSdkApiVersion, supportsJspi } from './api-version.mjs';
export { createMemoryPersistence, FxFencedError, FxJournalVersionError } from './memory-persistence.mjs';
export { listModels } from './models.mjs';
export { encodeXtermKeyEvent, xtermAdapter } from './xterm.mjs';

export type GxWasmSource = string | URL | BufferSource | Response | WebAssembly.Module |
  Promise<BufferSource | Response | WebAssembly.Module>;

import type { GxCredentialOptions, GxGatewayOptions } from './engine-types.mjs';
export interface GxWasmOptions extends GxCredentialOptions, GxGatewayOptions {
  wasm: GxWasmSource;
  workspace: string;
  stateDir: string;
  model?: string;
  provider?: import('./engine-types.mjs').GxCoreOptions['provider'];
  fetch?(url: string, init: RequestInit): Response | Promise<Response>;
  baseURL?: string;
  apiKey?: string;
  effort?: string;
  fast?: boolean;
  ultrafast?: boolean;
  instructions?: string;
  permissionMode?: 'ask' | 'auto' | 'full-access';
  readCheckpointImage?(digest: string): ArrayBuffer | ArrayBufferView | null | undefined |
    Promise<ArrayBuffer | ArrayBufferView | null | undefined>;
  signal?: AbortSignal;
}
export function serveACP(options: GxWasmOptions, input: ReadableStream<Uint8Array>, output: WritableStream<Uint8Array>): Promise<void>;
