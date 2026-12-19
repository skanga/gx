import fs from 'node:fs';
import { createRequire } from 'node:module';
import { resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { libgxApiVersion } from './api-version.mjs';
import { loadModule } from './wasm-module.mjs';

const require = createRequire(import.meta.url);
const defaultAddon = new URL('../dist/libgx.node', import.meta.url);

function addonPath(source = defaultAddon) {
  if (source instanceof URL || typeof source === 'string' && source.startsWith('file:')) return fileURLToPath(source);
  if (typeof source === 'string') return resolve(source);
  if (source && typeof source === 'object') return null;
  throw new TypeError('nativeAddon must be a module, path, URL, false, or undefined');
}

function checkedAddon(candidate) {
  const addon = candidate?.default ?? candidate;
  const version = addon?.libgxApiVersion;
  // Older gx addons predate the version export.
  if (version !== undefined && version !== libgxApiVersion) {
    throw Object.assign(new Error(`native addon API version ${version} is incompatible with expected API version ${libgxApiVersion}`),
      { code:'LIBFX_NATIVE_API_MISMATCH' });
  }
  return addon;
}

// openCore is synchronous. The async factories can also import modules
// that use top-level await.
export function loadAddon(source) {
  const path = addonPath(source);
  return checkedAddon(path === null ? source : require(path));
}

async function importAddon(source, path) {
  if (path === null || path.endsWith('.node')) return loadAddon(source);
  return checkedAddon(await import(pathToFileURL(path).href));
}

// Share the compiled code across probes and instances, never their Go runtimes.
const localModules = new Map();

function localModule(source) {
  const path = resolve(source instanceof URL ? fileURLToPath(source) : source);
  const cached = localModules.get(path);
  if (cached) return cached;
  const pending = fs.promises.readFile(path).then(loadModule);
  localModules.set(path, pending);
  pending.catch(() => localModules.delete(path));
  return pending;
}

async function loadWasm(surface, source) {
  source ??= surface === 'agent'
    ? new URL('../dist/gx-acp.wasm', import.meta.url)
    : new URL('../dist/gx-term.wasm', import.meta.url);
  if (typeof source === 'string' && source.startsWith('file:')) source = new URL(source);
  const local = source instanceof URL ? source.protocol === 'file:'
    : typeof source === 'string' && !/^(https?:|data:)/i.test(source);
  const module = await (local ? localModule(source) : loadModule(source));
  const names = new Set(WebAssembly.Module.exports(module).map(e => e.name));
  if (!names.has('run') || !names.has('resume') || !names.has('mem') ||
      names.has(surface === 'agent' ? 'gx_terminal' : 'gx_acp')) {
    throw new Error('expected the gx ' + surface + ' WebAssembly build');
  }
  if (typeof globalThis.Go !== 'function') {
    const runtime = new URL('../dist/wasm_exec.js', import.meta.url);
    if (!fs.existsSync(runtime)) throw new Error('load the matching Go wasm_exec.js or install it in dist');
    globalThis.fs ??= fs;
    require(fileURLToPath(runtime));
  }
  const imports = new globalThis.Go().importObject;
  for (const entry of WebAssembly.Module.imports(module)) {
    if (!imports[entry.module]?.[entry.name]) throw new Error('incompatible Go wasm_exec.js');
  }
  return module;
}

async function select({ surface = 'agent', backend = 'auto', nativeAddon, wasm }) {
  if (!['agent', 'terminal'].includes(surface)) throw new TypeError('surface must be "agent" or "terminal"');
  if (!['auto', 'native', 'wasm'].includes(backend)) throw new TypeError('backend must be "auto", "native", or "wasm"');
  if (nativeAddon !== undefined && nativeAddon !== false && typeof nativeAddon !== 'string' &&
      (!nativeAddon || typeof nativeAddon !== 'object')) throw new TypeError('invalid nativeAddon');
  if (wasm !== undefined && typeof wasm !== 'string' && !(wasm instanceof URL || wasm instanceof Response ||
      wasm instanceof Promise || wasm instanceof WebAssembly.Module || wasm instanceof ArrayBuffer || ArrayBuffer.isView(wasm))) {
    throw new TypeError('wasm must be a URL, Response, ArrayBuffer, typed array, or WebAssembly.Module');
  }
  const attempts = [];
  let lastError;
  function failure(backend, code, message, cause) {
    const reason = { code, message };
    lastError = cause;
    if (typeof cause?.code === 'string' || typeof cause?.code === 'number') reason.causeCode = cause.code;
    attempts.push({ backend, available: false, reason });
  }
  function success(backend, implementation) {
    attempts.push({ backend, available: true, reason: null });
    return { info: { surface, backend, attempts }, implementation };
  }
  if (backend !== 'wasm') {
    if (nativeAddon === false) {
      failure('native', 'LIBFX_NATIVE_DISABLED', 'native addon loading is disabled');
    } else {
      let path;
      try {
        path = addonPath(nativeAddon);
        const addon = await importAddon(nativeAddon, path);
        const method = surface === 'agent' ? 'openCore' : 'createGxTerminal';
        if (typeof addon?.[method] === 'function') return success('native', addon);
        failure('native', 'LIBFX_NATIVE_SURFACE_MISSING', 'native addon does not provide ' + method + '()');
      } catch (error) {
        const missing = path && ['MODULE_NOT_FOUND', 'ERR_MODULE_NOT_FOUND', 'ENOENT'].includes(error?.code)
          && !fs.existsSync(path);
        if (error?.code === 'LIBFX_NATIVE_API_MISMATCH') {
          failure('native', error.code, error.message);
        } else {
          failure('native', missing ? 'LIBFX_NATIVE_ARTIFACT_MISSING' : 'LIBFX_NATIVE_LOAD_FAILED',
            error?.message ?? String(error), error);
        }
      }
    }
  }
  if (backend !== 'native') {
    try {
      return success('wasm', await loadWasm(surface, wasm));
    } catch (error) {
      failure('wasm', 'LIBFX_WASM_LOAD_FAILED', error?.message ?? String(error), error);
    }
  }
  return { info: { surface, backend: 'unavailable', attempts }, lastError };
}

export async function getBackendInfo(options = {}) {
  if (!options || typeof options !== 'object' || Array.isArray(options)) throw new TypeError('getBackendInfo() options must be an object');
  for (const key of Object.keys(options)) {
    if (!['surface', 'backend', 'nativeAddon', 'wasm'].includes(key)) throw new TypeError('getBackendInfo() does not accept ' + key);
  }
  return (await select(options)).info;
}

export async function resolveBackend(surface, { backend, nativeAddon, wasm }) {
  const result = await select({ surface, backend, nativeAddon, wasm });
  if (!result.implementation) {
    const reasons = result.info.attempts.map(a => a.reason);
    if (result.lastError && (backend !== 'native' || nativeAddon !== undefined)) throw result.lastError;
    const code = backend === 'native' ? 'LIBFX_NATIVE_UNAVAILABLE' : reasons.at(-1).code;
    throw Object.assign(new Error(reasons.map(r => r.message).join('; '), { cause:result.lastError }), { code });
  }
  return result;
}
