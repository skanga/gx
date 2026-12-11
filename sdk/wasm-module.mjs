// Adapted from vercel-labs/fx. See notices/fx-LICENSE.
const urls = new Map();
const objects = new WeakMap();

async function compile(input) {
  if (typeof input === 'string') return loadModule(await fetch(input));
  if (input && typeof input.then === 'function') return loadModule(await input);
  if (input instanceof WebAssembly.Module) return input;
  if (input instanceof Response) {
    if (!input.ok) throw new Error('WebAssembly download failed (HTTP ' + input.status + ')');
    const mime = input.headers.get('content-type')?.split(';', 1)[0].trim().toLowerCase();
    if (mime === 'application/wasm' && typeof WebAssembly.compileStreaming === 'function') {
      return WebAssembly.compileStreaming(input);
    }
    return WebAssembly.compile(await input.arrayBuffer());
  }
  if (input instanceof ArrayBuffer || ArrayBuffer.isView(input)) return WebAssembly.compile(input);
  throw new TypeError('wasm must be a URL, Response, bytes, or WebAssembly.Module');
}

export function loadModule(source) {
  if (source instanceof WebAssembly.Module) return Promise.resolve(source);
  if (source instanceof URL) source = source.href;
  const cache = typeof source === 'string' ? urls : objects;
  if (cache === objects && (source === null || typeof source !== 'object')) return compile(source);
  if (cache.has(source)) return cache.get(source);
  const pending = compile(source);
  cache.set(source, pending);
  pending.catch(() => cache.delete(source));
  return pending;
}
