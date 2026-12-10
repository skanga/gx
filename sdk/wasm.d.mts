export interface GxWasmOptions {
  wasm: BufferSource | WebAssembly.Module;
  workspace: string;
  stateDir: string;
  model?: string;
  provider?: 'chat' | 'codex';
  baseURL?: string;
  apiKey?: string;
  instructions?: string;
  permissionMode?: 'ask' | 'auto' | 'full-access';
  signal?: AbortSignal;
}
export function serveACP(options: GxWasmOptions, input: ReadableStream<Uint8Array>, output: WritableStream<Uint8Array>): Promise<void>;
