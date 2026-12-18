import { codexSubscription } from './chatgpt.mjs';
import { createSubscriptionAuthorizer, credentialMemory } from './subscription.mjs';
import { durableSessionId } from './shared-engine.mjs';

// Resolve credentials at the fetch boundary. The Go core receives a marker
// instead of the host's secrets and never opens a local subscription login.
export function providerFetch(options) {
  const { credentials, onCredentials, refreshLock, ...core } = options;
  if (credentials === undefined && onCredentials === undefined && refreshLock === undefined) return core;
  if (core.provider !== 'codex') throw new TypeError('subscription credentials need provider "codex"');
  if (core.apiKey !== undefined || core.baseURL !== undefined) {
    throw new TypeError('Codex credentials cannot be combined with apiKey or baseURL');
  }
  if (!core.model && !core.sessionId) throw new TypeError('provider "codex" needs a model');
  const fetch = core.fetch ?? globalThis.fetch;
  if (typeof fetch !== 'function') throw new TypeError('fetch must be a function');
  const auth = createSubscriptionAuthorizer([codexSubscription], {
    credentials, onCredentials, refreshLock, fetch, memory: core[credentialMemory],
  });
  const durableId = core[durableSessionId];
  return {
    ...core,
    apiKey: 'gx-host-credentials',
    fetch(url, init) {
      const spec = auth.specFor(url);
      if (!spec) throw new TypeError('unexpected Codex request destination');
      if (durableId) {
        init.headers.set('session-id', durableId);
        init.headers.set('x-client-request-id', durableId);
      }
      return auth.fetch(spec, url, fetch, url, init);
    },
  };
}
