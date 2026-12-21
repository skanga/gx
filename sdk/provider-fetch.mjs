import { gatewayFetch, gatewayOptions } from './gateway-fetch.mjs';
import { codexSubscription } from './chatgpt.mjs';
import { googleApiKeySpec } from './google.mjs';
import { grokSubscription } from './grok.mjs';
import { createSubscriptionAuthorizer, credentialMemory } from './subscription.mjs';
import { customProviderDefinition, customProviderSpec } from './custom-provider.mjs';
import { credentialSession, durableSessionId } from './shared-engine.mjs';

export function engineOptions(options) {
  if (!options || typeof options !== 'object' || Array.isArray(options)) throw new TypeError('createGxEngine() options must be an object');
  if (Object.hasOwn(options, 'env')) throw new TypeError('createGxEngine() does not accept env. Pass apiKey and model directly');
  return gatewayOptions(options);
}

// Credentials stay at the fetch boundary, outside the Go configuration.
export function providerFetch(options) {
  const { credentials, onCredentials, refreshLock, ...core } = gatewayOptions(options);
  const { provider } = core;
  const google = provider === 'google';
  const subscription = provider === 'codex' || provider === 'grok';
  if (!subscription) {
    if (onCredentials !== undefined) throw new TypeError('onCredentials needs provider "codex" or "grok"');
    if (refreshLock !== undefined) throw new TypeError('refreshLock needs provider "codex" or "grok"');
  }
  const hasCallbacks = credentials !== undefined || onCredentials !== undefined || refreshLock !== undefined;
  if (provider === 'gateway' && !hasCallbacks) return gatewayFetch(core);
  if (!google && provider !== 'grok' && !hasCallbacks) return core;
  const custom = provider !== null && typeof provider === 'object';
  if (!custom && !google && !subscription) throw new TypeError('credentials needs provider "google", "codex", "grok" or a custom provider');
  if (custom && typeof credentials !== 'function') throw new TypeError('credentials must be a function');
  if (typeof credentials !== 'function') throw new TypeError('provider "' + provider + '" needs a credentials() function');
  if (core.apiKey !== undefined || core.baseURL !== undefined) {
    throw new TypeError('Host credentials cannot be combined with apiKey or baseURL');
  }
  if (!core.model && !core.sessionId) throw new TypeError('provider "' + provider + '" needs a model');
  const fetch = core.fetch ?? globalThis.fetch;
  if (typeof fetch !== 'function') throw new TypeError('fetch must be a function');
  const durableId = core[durableSessionId];
  const sessionId = () => durableId ?? core[credentialSession]?.id ?? core.sessionId;
  let spec;
  if (custom) spec = customProviderSpec(customProviderDefinition(provider), sessionId);
  else if (google) spec = googleApiKeySpec(sessionId);
  else spec = provider === 'grok' ? grokSubscription : codexSubscription;
  const auth = createSubscriptionAuthorizer([spec], {
    credentials, onCredentials, refreshLock, fetch, memory: core[credentialMemory],
  });
  return {
    ...core,
    hostAuthorizedCustom: custom,
    ...(provider === 'codex' && {apiKey: 'gx-host-credentials'}),
    fetch(url, init) {
      if (!auth.specFor(url)) throw new TypeError('unexpected ' + spec.provider + ' request destination');
      if (durableId && provider === 'codex') {
        init.headers.set('session-id', durableId);
        init.headers.set('x-client-request-id', durableId);
      }
      if (durableId && provider === 'grok' && init.method === 'POST') init.headers.set('x-grok-conv-id', durableId);
      return auth.fetch(spec, url, fetch, url, init);
    },
  };
}
