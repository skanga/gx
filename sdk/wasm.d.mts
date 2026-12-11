export interface GxWasmOptions {
  wasm: BufferSource | WebAssembly.Module;
  workspace: string;
  stateDir: string;
  model?: string;
  provider?: import('./engine-types.mjs').GxCoreOptions['provider'];
  fetch?(url: string, init: RequestInit): Promise<Response>;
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
