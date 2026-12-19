import { gatewayOptions } from './gateway-fetch.mjs';
import { credentialMemory, createCredentialMemory } from './subscription.mjs';
import { modelChoice } from './model-choice.mjs';
import { durableEngine, durableSessionId } from './shared-engine.mjs';
import { hostTools } from './host-tools.mjs';
import { checkPromptInput } from './prompt-input.mjs';


// The snapshot wraps the opaque engine checkpoint with its journal position.
function seedSnapshot(value) {
  const bytes = ArrayBuffer.isView(value) ? new Uint8Array(value.buffer, value.byteOffset, value.byteLength)
    : value instanceof ArrayBuffer ? new Uint8Array(value) : null;
  if (!bytes) throw new TypeError('checkpoint must be bytes');
  const snapshot = new Uint8Array(22 + bytes.length);
  snapshot.set(new TextEncoder().encode('FXSN'));
  snapshot[4] = 1;
  const header = new DataView(snapshot.buffer);
  header.setBigUint64(5, 1n, true);
  header.setBigUint64(13, 1n, true);
  snapshot.set(bytes, 22);
  return snapshot;
}

function engineError(error, state) {
  if (error?.cause?.code === 'FX_FENCED') return error.cause;
  if (error?.code === 'FX_FENCED' || error?.[Symbol.for('libfx.coreAnswered')] || !state.exited) return error;
  return Object.assign(new Error('gx engine stopped during a durable turn', { cause: error }), {code: 'FX_HARNESS_STOPPED'});
}

function durableTurn(turn, state) {
  const result = turn.result.catch(error => { throw engineError(error, state); });
  result.catch(() => {});
  return {
    ...turn, result,
    endForSteer: () => turn[durableEngine].endForSteer(),
    async *[Symbol.asyncIterator]() {
      try { yield* turn; } catch (error) { throw engineError(error, state); }
    },
  };
}

export function gxHarness(createEngine, normalizeInstructions) {
  return ({ checkpoint, ...options }) => {
    for (const key of ['env', 'persistence', 'checkpointAfterBytes', 'sessionId', 'journalRecords', 'journalSnapshot', 'inputsDurable', 'toolContext']) {
      if (Object.hasOwn(options, key)) throw new TypeError('createGxAgent() does not accept ' + key);
    }
    options = gatewayOptions(options);
    if (options.credentials) options[credentialMemory] = createCredentialMemory();
    const rerunnable = new Set();
    for (const tool of hostTools(options.tools).descriptors) {
      if (tool.providerExecuted) continue;
      const spec = Array.isArray(options.tools) ? options.tools.find(item => item.name === tool.name) : options.tools[tool.name];
      if (typeof spec.idempotent !== 'boolean') throw new TypeError('tool ' + tool.name + ' must declare idempotent');
      if (spec.idempotent) rerunnable.add(tool.name);
    }
    return {
      ...(checkpoint === undefined ? {} : { seed: seedSnapshot(checkpoint) }),
      settings({ model, instructions } = {}) {
        if (model !== undefined) modelChoice({ model });
        if (instructions !== undefined) instructions = normalizeInstructions(instructions);
        if (model !== undefined || instructions !== undefined) return { model, instructions };
      },
      checkPrompt(input) { checkPromptInput(input, options); },
      async open({ store, sessionId, ready, context, settings }) {
        // gx can run workspace tools itself. Wait before opening the engine so
        // both built-in and host tools execute only under a confirmed claim.
        if (ready && !(await ready)) throw Object.assign(new Error('worker lost its session claim'), { code: 'FX_FENCED' });
        const engine = await createEngine({
          ...options,
          ...(settings?.model === undefined ? {} : modelChoice({ model: settings.model })),
          ...(settings?.instructions === undefined ? {} : { instructions: settings.instructions }),
          [durableSessionId]: sessionId,
          persistence: { ...store, marks: true }, checkpointAfterBytes: 64 * 1024,
          ...(context == null ? {} : { toolContext: context }),
        });
        const state = engine[durableEngine];
        return {
          get openTurn() { return state.openTurn; },
          prompt(input, opts) { return durableTurn(engine.prompt(input, opts), state); },
          resume({ rerun = true, afterCutoff = false, ...opts } = {}) {
            return durableTurn(engine.resume({ ...opts, [Symbol.for('libfx.resumeAfterCutoff')]: afterCutoff, onAmbiguous: call =>
              rerun && rerunnable.has(call.name) ? 'rerun' : undefined }), state);
          },
          async settled() {
            try { await state.settled(); } catch (error) { throw engineError(error, state); }
          },
          saveCheckpoint: state.saveCheckpoint,
          exportCheckpoint: engine.checkpoint,
          close: engine.close,
        };
      },
    };
  };
}
