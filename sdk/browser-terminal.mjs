import { modelChoice, normalizeInstructions } from './model-choice.mjs';
import { runWasm } from './wasm-runtime.mjs';

export async function createGxTerminal(options = {}) {
  const { terminal, onEvent } = options;
  if (!terminal) throw new TypeError('terminal is required');
  const emit = (type, detail) => {
    try { onEvent?.({type, timestamp:performance.now(), ...detail}); } catch {}
  };
  const choice = modelChoice(options);
  const instructions = options.instructions === undefined ? undefined : normalizeInstructions(options.instructions);
  const stop = new AbortController();
  const signal = options.signal ? AbortSignal.any([stop.signal, options.signal]) : stop.signal;
  if (!Number.isInteger(terminal.cols) || !Number.isInteger(terminal.rows)) throw new TypeError('terminal dimensions must be integers');
  const encoder = new TextEncoder();
  let controller, ended = false, aborted = false;
  const input = new ReadableStream({start(source) { controller = source; }, cancel() { ended = true; }});
  const output = new WritableStream({write(bytes) { return terminal.write(bytes); }});
  function write(data) {
    if (!ended) controller.enqueue(typeof data === 'string' ? encoder.encode(data) : data);
  }
  function endInput() {
    if (ended) return;
    ended = true;
    controller.close();
  }
  let resolveReady, rejectReady;
  const interactive = new Promise((resolve, reject) => { resolveReady = resolve; rejectReady = reject; });
  interactive.catch(() => {});
  const host = {
    env: options.env,
    get cols() { return terminal.cols; },
    get rows() { return terminal.rows; },
    ready() { Promise.resolve().then(() => terminal.drain?.()).then(resolveReady, rejectReady); },
    async copy(text) {
      try {
        const clipboard = options.clipboard === undefined ? globalThis.navigator?.clipboard : options.clipboard;
        if (typeof clipboard?.writeText !== 'function' || await clipboard.writeText(text) === false) return false;
        emit('clipboard.copy', {length:text.length});
        return true;
      } catch (error) {
        emit('clipboard.copy_error', {error});
        return false;
      }
    },
    async openUrl(url) {
      try { return typeof options.openUrl === 'function' && await options.openUrl(url) !== false; }
      catch { return false; }
    },
    endInput,
  };
  const subscriptions = [];
  function release() {
    for (const [source, dispose] of subscriptions.splice(0)) {
      try { dispose?.(); } catch (error) { emit('terminal.cleanup_error', {source, error}); }
    }
  }
  function resize() {
    host.notifyResize?.();
    emit('terminal.resize', {cols:terminal.cols, rows:terminal.rows});
  }
  function abort() {
    aborted = true;
    stop.abort();
    release();
    endInput();
  }
  emit('runtime.start', {surface:'terminal'});
  try {
    subscriptions.push(['data', terminal.onData(write)]);
    if (terminal.onKeyData) subscriptions.push(['key_data', terminal.onKeyData(write)]);
    subscriptions.push(['resize', terminal.onResize(resize)]);
  } catch (error) { abort(); throw error; }

  let started;
  const opening = new Promise(resolve => { started = resolve; });
  host.start = () => { started(); emit('runtime.ready', {surface:'terminal'}); };
  const runtime = runWasm({...options, ...choice, instructions, signal}, input, output, host);
  const exited = runtime.then(() => aborted ? 130 : 0, error => {
    rejectReady(error);
    return aborted ? 130 : 1;
  }).then(code => {
    release();
    rejectReady(new Error('gx terminal exited before becoming interactive'));
    emit('runtime.exit', {surface:'terminal', code});
    return code;
  });
  await Promise.race([opening, runtime]);
  return {interactive, exited, write, resize, abort};
}
