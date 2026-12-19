import { engineOptions } from './provider-fetch.mjs';
import { utf8 } from './bytes.mjs';
import { modelChoice, normalizeInstructions } from './model-choice.mjs';
import { normalizeObserve } from './observation.mjs';
import { connectEngine, credentialSession } from './shared-engine.mjs';
import { serveACP } from './wasm-runtime.mjs';
import { gxHarness } from './gx-harness.mjs';
import { createDurableAgentFactory, memory } from './durable.mjs';

export async function createGxEngine(options) {
  options = engineOptions(options);
  const observer = normalizeObserve(options);
  options = {...options, [credentialSession]: {}};
  const choice = modelChoice(options);
  const instructions = normalizeInstructions(options.instructions);
  const images = options.persistence?.[Symbol.for('libfx.persistenceImages')];
  if (images != null && (typeof images.get !== 'function' || typeof images.put !== 'function')) {
    throw new TypeError('the persistence image store requires get and put');
  }
  let readFailure;
  const readCheckpointImage = options.readCheckpointImage ?? (images && (async digest => {
    try { return await images.get(digest); } catch (error) { readFailure = {error}; throw error; }
  }));
  const writeCheckpointImage = options.writeCheckpointImage ?? (images && ((digest, bytes) => images.put(digest, bytes)));
  const input = new TransformStream();
  const output = new TransformStream();
  const writer = input.writable.getWriter();
  const abort = new AbortController();
  const signal = options.signal ? AbortSignal.any([abort.signal, options.signal]) : abort.signal;
  const runtime = serveACP({...options, ...choice, instructions, signal, readCheckpointImage}, input.readable, output.writable);
  let ending = false;
  return connectEngine({
    async *[Symbol.asyncIterator]() {
      const reader = output.readable.getReader();
      try {
        for (;;) {
          const {value, done} = await reader.read();
          if (done) return;
          yield value;
        }
      } finally { reader.releaseLock(); }
    },
    closedPromise: runtime,
    onError(handler) {
      runtime.catch(error => {
        handler(error);
        // Startup can fail before the core takes ownership of the streams.
        if (!output.writable.locked) output.writable.abort(error).catch(() => {});
        if (!input.readable.locked) input.readable.cancel(error).catch(() => {});
      });
    },
    get writableEnded() { return ending; },
    write(frame) { writer.write(typeof frame === 'string' ? utf8(frame) : frame).catch(error => abort.abort(error)); },
    end() {
      ending = true;
      writer.close().catch(error => abort.abort(error));
    },
    destroy(error) { abort.abort(error); },
  }, {...options, ...choice, observer, writeCheckpointImage}).catch(error => {
    throw readFailure ? readFailure.error : error;
  });
}

export const createGxAgent = createDurableAgentFactory({
  name: 'createGxAgent', label: 'gx agent', defaultDurability: () => memory(),
  harness: gxHarness(createGxEngine, normalizeInstructions),
});
