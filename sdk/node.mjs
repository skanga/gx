export { libgxApiVersion, gxSdkApiVersion, supportsJspi } from './api-version.mjs';
import { coreProviderOptions } from './custom-provider.mjs';
import { normalizeObserve } from './observation.mjs';
import { modelChoice, normalizeInstructions } from './model-choice.mjs';
import { createDurableAgentFactory, checkHandOffBound } from './durable.mjs';
import { gxHarness } from './gx-harness.mjs';
import { connectEngine } from './node-engine.mjs';
import { closeSync } from 'node:fs';
import { credentialSession } from './shared-engine.mjs';
import { providerFetch, engineOptions } from './provider-fetch.mjs';
import { serveFetch } from './node-fetch.mjs';
import { loadAddon, resolveBackend } from './node-backend.mjs';
import { Duplex } from 'node:stream';
import { createInterface } from 'node:readline';
import { Socket } from 'node:net';
import { tmpdir } from 'node:os';
import { resolve } from 'node:path';
export { getBackendInfo } from './node-backend.mjs';

export { createMemoryPersistence, FxFencedError, FxJournalVersionError } from './journal.mjs';
export { memory, wakeHandler } from './durable.mjs';
export { encodeXtermKeyEvent, xtermAdapter } from './xterm.mjs';
export { listModels } from './models.mjs';

/** Open an in-process, duplex ACP transport. End the stream to release the session. */
export function openCore(input) {
  return startCore(prepareCore(input));
}

function prepareCore(input) {
  const { nativeAddon, workspace, stateDir, readCheckpointImage, fetch, ...options } = providerFetch(input);
  if (!workspace || !stateDir) throw new TypeError('workspace and stateDir are required');
  const provider = coreProviderOptions(options.provider, options.model, options.sessionId);
  const addon = loadAddon(nativeAddon);
  if (readCheckpointImage !== undefined && typeof readCheckpointImage !== 'function') {
    throw new TypeError('readCheckpointImage must be a function');
  }
  if (fetch !== undefined && typeof fetch !== 'function') throw new TypeError('fetch must be a function');
  const config = JSON.stringify({
    ...options, ...provider, ...modelChoice(options), workspace: resolve(workspace), stateDir: resolve(stateDir),
    checkpointImageReader: readCheckpointImage !== undefined, hostFetch: fetch !== undefined,
  });
  return { addon, config, readCheckpointImage, fetch };
}

function startCore({ addon, config, readCheckpointImage, fetch }) {
  const fds = addon.openCore(config);
  const sockets = [];
  try {
    for (const [i, fd] of fds.entries()) {
      sockets.push(new Socket({ fd, readable: i % 2 === 0, writable: i % 2 !== 0 }));
    }
    const [readable, writable, imageQueries, imageReplies] = sockets;
    writable.once('finish', () => writable.destroy());
    const stream = Duplex.from({ readable, writable });
    if (readCheckpointImage) {
      if (!imageQueries || !imageReplies) throw new Error('native addon does not support checkpoint image reads');
      const stopImages = () => { imageQueries.destroy(); imageReplies.destroy(); };
      stream.once('close', stopImages);
      writable.once('finish', stopImages);
      imageReplies.on('error', error => stream.destroy(error));
      serveImageReads(imageQueries, imageReplies, readCheckpointImage).catch(error => stream.destroy(error));
    }
    if (fetch) {
      const offset = readCheckpointImage ? 4 : 2;
      if (sockets.length !== offset + 2) throw new Error('native addon does not support host fetch');
      serveFetch(sockets[offset], sockets[offset + 1], fetch, stream);
    }
    return stream;
  } catch (error) {
    for (const socket of sockets) socket.destroy();
    for (const fd of fds.slice(sockets.length)) closeSync(fd);
    throw error;
  }
}

// The Go decoder issues one digest at a time. Send raw bytes on a separate
// pipe so even a large prompt image fits without an ACP JSON frame.
async function serveImageReads(input, output, readImage) {
  for await (const digest of createInterface({ input })) {
    if (!/^[0-9a-f]{64}$/.test(digest)) throw new Error('invalid checkpoint image digest');
    let bytes;
    try {
      const value = await readImage(digest);
      if (ArrayBuffer.isView(value)) bytes = new Uint8Array(value.buffer, value.byteOffset, value.byteLength);
      else if (value instanceof ArrayBuffer) bytes = new Uint8Array(value);
      else if (value != null) throw new TypeError('expected checkpoint image bytes');
      if (bytes?.byteLength > 20 * 1024 * 1024) throw new RangeError('checkpoint image is too large');
    } catch (error) {
      if (output.destroyed) return;
      const message = Buffer.from(String(error?.message ?? error).slice(0, 1024) || 'checkpoint image read failed');
      const header = Buffer.alloc(4);
      // Negative lengths carry error text, zero denotes a missing image.
      header.writeInt32LE(-message.length);
      output.write(Buffer.concat([header, message]));
      continue;
    }
    if (output.destroyed) return;
    const header = Buffer.alloc(4);
    // Zero means absent. An empty byte array is present but cannot match
    // an image digest. Negative error lengths occupy -1 through -4096.
    header.writeInt32LE(bytes?.byteLength === 0 ? -4097 : bytes?.byteLength ?? 0);
    output.write(header);
    if (bytes?.byteLength) output.write(bytes);
  }
}

// Retry only native startup. Once a session is connected, retrying could
// replay host callbacks or start a second session with different state.
async function fallbackModule(surface, backend, wasm, options, error) {
  const code = error?.code;
  if (backend === 'native' || options.sessionId || options.signal?.aborted ||
      code === 'LIBFX_MODEL_UNSUPPORTED_FAST' || code === 'LIBFX_MODEL_UNSUPPORTED_EFFORT' ||
      (typeof code === 'string' && code.startsWith('LIBFX_MODEL_METADATA_'))) throw error;
  try {
    return (await resolveBackend(surface, { backend:'wasm', wasm })).implementation;
  } catch (cause) {
    throw new AggregateError([error, cause], 'Native startup and WebAssembly loading both failed', { cause });
  }
}

async function wasmEngine(options, wasm) {
  if (options.sessionId) throw new TypeError('WebAssembly requires a checkpoint to reopen a session');
  const browser = await import('./browser-engine.mjs');
  return browser.createGxEngine({ fetch: globalThis.fetch, ...options, wasm });
}

/** Start or reopen a local gx session and stream its prompt events. */
export async function createGxEngine(input) {
  const { backend, nativeAddon, wasm, ...options } = engineOptions(input);
  const selected = await resolveBackend('agent', { backend, nativeAddon, wasm });
  if (selected.info.backend === 'wasm') return wasmEngine(options, selected.implementation);
  const nativeOptions = { ...options, nativeAddon:selected.implementation, [credentialSession]:{} };
  const observer = normalizeObserve(options);
  const { observe, hooks, checkpoint, journalSnapshot, journalRecords, persistence, checkpointAfterBytes, resizeImage, writeCheckpointImage, instructions, tools, toolContext, ...coreOptions } = nativeOptions;
  Object.assign(coreOptions, modelChoice(coreOptions));
  const imageStore = persistence?.[Symbol.for('libfx.persistenceImages')];
  if (imageStore != null && (typeof imageStore.get !== 'function' || typeof imageStore.put !== 'function')) {
    throw new TypeError('the persistence image store requires get and put');
  }
  let readFailure;
  if (coreOptions.readCheckpointImage === undefined && imageStore != null) {
    coreOptions.readCheckpointImage = async digest => {
      try {
        const value = await imageStore.get(digest);
        if (value != null && !(value instanceof ArrayBuffer) && !ArrayBuffer.isView(value)) {
          throw new TypeError('an image the image store returns must be bytes');
        }
        return value;
      } catch (error) {
        readFailure = { error };
        throw error;
      }
    };
  }
  const writeImage = writeCheckpointImage === undefined && imageStore != null
    ? (digest, bytes) => imageStore.put(digest, bytes) : writeCheckpointImage;
  if (instructions !== undefined || coreOptions.systemPrompt === undefined) {
    coreOptions.hostInstructions = normalizeInstructions(instructions);
  }
  const prepared = prepareCore(coreOptions);
  let stream;
  try {
    stream = startCore(prepared);
  } catch (error) {
    return wasmEngine(options, await fallbackModule('agent', backend, wasm, options, error));
  }
  try {
    return await connectEngine(stream, { ...coreOptions, observer, checkpoint, journalSnapshot, journalRecords, persistence, checkpointAfterBytes, resizeImage, writeCheckpointImage: writeImage, tools, toolContext });
  } catch (error) {
    if (readFailure) throw readFailure.error;
    throw error;
  }
}

const environments = new Map();
function environmentDurability() {
  const dir = process.env.VERCEL ? null : resolve(process.env.GX_SESSIONS_DIR || process.env.FX_SESSIONS_DIR || resolve(tmpdir(), 'libgx', 'sessions'));
  if (!environments.has(dir)) {
    const load = dir === null
      ? import('./durable/vercel.mjs').then(({ vercel }) => vercel())
      : import('./durable/local.mjs').then(({ local }) => local({ dir }));
    environments.set(dir, load.catch(error => { environments.delete(dir); throw error; }));
  }
  return environments.get(dir);
}
const createDurableGxAgent = createDurableAgentFactory({
  name: 'createGxAgent', label: 'gx agent', defaultShared: true,
  defaultDurability: environmentDurability,
  harness: gxHarness(createGxEngine, normalizeInstructions),
});

// How long a turn may run on after SIGTERM before it is cut off: half the
// 500 ms a Vercel function gets, so the cut-off's writes fit in the rest.
const sigtermHandOffMs = 250;
// The agents that hand off on SIGTERM, each with its bound; one process
// listener serves them all.
const sigtermAgents = new Map();
let sigtermHandingOff = false;

/**
 * An agent whose sessions survive crashes, timeouts and redeployments. It
 * does no I/O until a session is used. On SIGTERM it hands its turns off
 * (`agent.handOff()`) before the process exits, unless `handOffOnSigterm` is
 * false.
 */
export function createGxAgent(options = {}) {
  // Options that are not an object get the factory's own error.
  if (!options || typeof options !== "object" || Array.isArray(options)) return createDurableGxAgent(options);
  const { handOffOnSigterm = true, ...agentOptions } = options;
  const within = sigtermBound(handOffOnSigterm);
  const agent = createDurableGxAgent(agentOptions);
  if (within !== null) watchSigterm(agent, within);
  return agent;
}

// The bound `handOffOnSigterm` sets, in milliseconds, or null when it is off.
function sigtermBound(option) {
  if (option === false) return null;
  if (option === true) return sigtermHandOffMs;
  if (option === null || typeof option !== "object" || Array.isArray(option)) {
    throw new TypeError("createGxAgent() handOffOnSigterm must be true, false, or { within }");
  }
  const { within = sigtermHandOffMs } = option;
  return checkHandOffBound(within, "createGxAgent() handOffOnSigterm within");
}

// The agent hands off on SIGTERM until it closes.
function watchSigterm(agent, within) {
  if (sigtermAgents.size === 0) process.on("SIGTERM", handOffAll);
  sigtermAgents.set(agent, within);
  const close = agent.close.bind(agent);
  agent.close = () => {
    sigtermAgents.delete(agent);
    if (sigtermAgents.size === 0 && !sigtermHandingOff) process.removeListener("SIGTERM", handOffAll);
    return close();
  };
}

// Hands every agent off, then raises SIGTERM again, so the process ends as it
// would have without libfx: a listener that let libfx go first, such as
// signal-exit's, sees the signal once libfx no longer listens, and Node.js
// exits when no listener is left. An app's own listener sees it again.
async function handOffAll() {
  if (sigtermHandingOff) return;
  sigtermHandingOff = true;
  await Promise.allSettled([...sigtermAgents].map(([agent, within]) => agent.handOff({ within })));
  process.removeListener("SIGTERM", handOffAll);
  process.kill(process.pid, "SIGTERM");
}

export async function createGxTerminal({ backend, nativeAddon, wasm, ...options } = {}) {
  const selected = await resolveBackend('terminal', { backend, nativeAddon, wasm });
  let implementation = selected.implementation;
  if (selected.info.backend === 'native') {
    try {
      return await implementation.createGxTerminal(options);
    } catch (error) {
      implementation = await fallbackModule('terminal', backend, wasm, options, error);
    }
  }
  const browser = await import('./browser-terminal.mjs');
  return browser.createGxTerminal({ fetch: globalThis.fetch, ...options, wasm: implementation });
}
