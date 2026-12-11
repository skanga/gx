import { once } from 'node:events';
import { resolve } from 'node:path';
import { connectEngine as connect } from './shared-engine.mjs';
export { durableEngine, durableSessionId, FxJournalVersionError } from './shared-engine.mjs';

export function connectEngine(stream, options) {
  return connect({
    [Symbol.asyncIterator]: () => stream[Symbol.asyncIterator](),
    closedPromise: once(stream, 'close'),
    onError: handler => stream.on('error', handler),
    get writableEnded() { return stream.writableEnded; },
    write: text => stream.write(text),
    end: () => stream.end(),
    destroy: error => stream.destroy(error),
  }, {...options, workspace: resolve(options.workspace)});
}
