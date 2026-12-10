// Run one Go instance per ACP connection. Each instance receives only its own
// stream endpoints, even when several hosts share the same JavaScript realm.
export async function serveACP({wasm, workspace, stateDir, model, provider, baseURL, apiKey,
  instructions, permissionMode, signal}, input, output) {
  if (typeof globalThis.Go !== 'function') throw new Error('load the matching Go wasm_exec.js before serveACP');
  if (!workspace || !stateDir) throw new TypeError('workspace and stateDir are required');
  signal?.throwIfAborted();
  const go = new globalThis.Go();
  const instantiated = await WebAssembly.instantiate(wasm, go.importObject);
  signal?.throwIfAborted();
  const key = 'gx-acp-' + crypto.randomUUID();
  const config = JSON.stringify({workspace, stateDir, model, provider, baseURL, apiKey,
    hostInstructions: instructions, permissionMode});
  const reader = input.getReader();
  let writer;
  try { writer = output.getWriter(); } catch (error) { reader.releaseLock(); throw error; }
  let remaining, finished = false, failure;
  const cancel = new AbortController();
  const abort = () => cancel.abort(signal.reason);
  signal?.addEventListener('abort', abort, {once: true});
  writer.closed.catch(error => cancel.abort(error));
  function interruptible(operation) {
    return new Promise((resolve, reject) => {
      const interrupted = () => reject(cancel.signal.reason);
      if (cancel.signal.aborted) interrupted();
      else cancel.signal.addEventListener('abort', interrupted, {once: true});
      operation.then(resolve, reject).finally(() => cancel.signal.removeEventListener('abort', interrupted));
    });
  }
  globalThis[key] = {
    config,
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
    await go.run(instantiated.instance ?? instantiated);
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
    delete globalThis[key];
    signal?.removeEventListener('abort', abort);
    reader.releaseLock();
    writer.releaseLock();
  }
}
