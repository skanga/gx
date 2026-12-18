import { createInterface } from 'node:readline';
import { createHostFetch } from './wasm-fetch.mjs';

// Keep the reader available for cancellation while a host promise is pending.
// The Go side asks for one bounded chunk at a time per response.
export function serveFetch(input, output, fetch, stream) {
  const requests = new Map();
  const runtime = new AbortController();
  const start = createHostFetch(fetch, runtime.signal, operation => operation);
  function shutdown() {
    runtime.abort();
    requests.clear();
    input.destroy();
    output.destroy();
  }
  stream.once('close', shutdown);
  input.once('close', shutdown);
  const fail = error => stream.destroy(error);
  output.on('error', fail);
  const lines = createInterface({ input });
  lines.on('error', fail);
  lines.on('line', line => {
    try { dispatch(JSON.parse(line)).catch(fail); } catch (error) { fail(error); }
  });

  async function dispatch({ id, op, url, method, headers, body, aborted }) {
    if (op === 'close') {
      const state = requests.get(id);
      if (aborted || !state?.response) state?.controller.abort();
      else state.response.close();
      requests.delete(id);
      return;
    }
    let state = requests.get(id);
    if (op === 'fetch') {
      state = { controller: new AbortController() };
      requests.set(id, state);
    }
    if (!state) return;
    let reply;
    try {
      if (op === 'fetch') {
        state.response = await start(url, method, JSON.stringify(headers),
          body == null || method === 'GET' || method === 'HEAD' ? undefined : Buffer.from(body, 'base64'), state.controller.signal);
        reply = { status: state.response.status, headers: JSON.parse(state.response.headers) };
      } else {
        const bytes = await state.response.read(64 * 1024);
        reply = { data: bytes && Buffer.from(bytes).toString('base64') };
      }
    } catch (error) {
      reply = { error: String(error?.message || 'host fetch failed').slice(0, 4096) };
    }
    if (requests.has(id)) output.write(JSON.stringify({ id, ...reply }) + '\n');
  }
}
