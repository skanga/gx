import { providerFetch } from './provider-fetch.mjs';
import { loadModule } from './wasm-module.mjs';
import { createHostFetch } from './wasm-fetch.mjs';
import { coreProviderOptions } from './custom-provider.mjs';

export async function runWasm(options, input, output, terminal) {
  const {wasm, workspace, stateDir, model, provider, baseURL, apiKey, hostAuthorizedCustom,
  fetch: hostFetch, systemPrompt, instructions, effort, fast, ultrafast, permissionMode, signal, readCheckpointImage} = providerFetch(options);
  if (typeof globalThis.Go !== 'function') throw new Error('load the matching Go wasm_exec.js before serveACP');
  if (!workspace || !stateDir) throw new TypeError('workspace and stateDir are required');
  if (hostFetch !== undefined && typeof hostFetch !== 'function') throw new TypeError('fetch must be a function');
  signal?.throwIfAborted();
  const providerOptions = coreProviderOptions(provider, model);
  const go = new globalThis.Go();
  if (terminal?.env !== undefined) {
    const env = Object.entries(terminal.env);
    for (const [name, value] of env) {
      if (!name || /[=\0]/.test(name) || typeof value !== 'string' || value.includes('\0')) {
        throw new TypeError('invalid terminal environment entry');
      }
    }
    go.env = Object.fromEntries(env);
  }
  const cancel = new AbortController();
  function interruptible(operation, signal = cancel.signal) {
    return new Promise((resolve, reject) => {
      const interrupted = () => reject(signal.reason);
      if (signal.aborted) interrupted();
      else signal.addEventListener('abort', interrupted, {once: true});
      operation.then(resolve, reject).finally(() => signal.removeEventListener('abort', interrupted));
    });
  }
  const module = await interruptible(loadModule(wasm), signal);
  signal?.throwIfAborted();
  const instantiated = await interruptible(WebAssembly.instantiate(module, go.importObject), signal);
  signal?.throwIfAborted();
  const key = 'gx-acp-' + crypto.randomUUID();
  const config = JSON.stringify({workspace, stateDir, model, ...providerOptions, baseURL, apiKey, hostAuthorizedCustom,
    systemPrompt, hostInstructions: instructions, effort, fast, ultrafast, permissionMode});
  const reader = input.getReader();
  let writer;
  try { writer = output.getWriter(); } catch (error) { reader.releaseLock(); throw error; }
  let remaining, finished = false, failure;
  const abort = () => cancel.abort(signal.reason);
  signal?.addEventListener('abort', abort, {once: true});
  writer.closed.catch(error => cancel.abort(error));
  globalThis[key] = {
    config, terminal,
    ...(hostFetch && {fetchResponse:createHostFetch(hostFetch, cancel.signal, interruptible)}),
    ...(terminal && {terminalEffect(method, value, requestSignal) {
      const signal = requestSignal ? AbortSignal.any([requestSignal, cancel.signal]) : cancel.signal;
      return interruptible(terminal[method](value), signal);
    }}),
    ...(readCheckpointImage && {async readImage(digest) {
      const value = await interruptible(Promise.resolve().then(() => readCheckpointImage(digest)));
      if (value == null) return null;
      if (value instanceof ArrayBuffer) return new Uint8Array(value);
      if (ArrayBuffer.isView(value)) return new Uint8Array(value.buffer, value.byteOffset, value.byteLength);
      throw new TypeError('checkpoint image reader must return bytes');
    }}),
    async read(size) {
      while (!remaining?.length) {
        const {value, done} = await interruptible(reader.read());
        if (done) return null;
        if (!(value instanceof Uint8Array)) throw new TypeError('ACP input must contain Uint8Array chunks');
        remaining = value;
      }
      const next = remaining.subarray(0, size);
      remaining = remaining.subarray(next.length);
      return next;
    },
    write(bytes) { return interruptible(writer.write(bytes)); },
    finish(message) {
      finished = true;
      if (message !== null) failure = new Error(message);
    },
  };
  try {
    go.argv = ['gx-acp', key];
    terminal?.start();
    await go.run(instantiated);
    signal?.throwIfAborted();
    if (!finished) throw new Error('gx WebAssembly core exited before completing ACP');
    if (failure) throw failure;
    await writer.close();
  } catch (error) {
    // A host sink can keep its own write pending indefinitely. Initiate cleanup
    // without making runtime termination depend on that write.
    reader.cancel(error).catch(() => {});
    writer.abort(error).catch(() => {});
    throw error;
  } finally {
    // wasm_exec.js can leave Go scheduler alarms pending after main returns.
    // Each alarm belongs to this instance and would resume an exited program.
    if (go.exited && go._scheduledTimeouts instanceof Map) {
      for (const timer of go._scheduledTimeouts.values()) clearTimeout(timer);
      go._scheduledTimeouts.clear();
    }
    delete globalThis[key];
    signal?.removeEventListener('abort', abort);
    reader.releaseLock();
    writer.releaseLock();
  }
}

// Run one Go instance per ACP connection. Each instance receives only its own
// stream endpoints, even when several hosts share the same JavaScript realm.
export function serveACP(options, input, output) {
  return runWasm(options, input, output);
}
