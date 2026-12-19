import { byteLength } from './bytes.mjs';
import { withoutCredentials } from './subscription.mjs';
import { tokenString } from './credentials.mjs';
import { credentialSession, durableSessionId } from './shared-engine.mjs';

const catalog = 'https://ai-gateway.vercel.sh/coding-agent/v1/models';
const generate = 'https://ai-gateway.vercel.sh/v4/ai/language-model';

const catalogBody = Symbol('gatewayCatalog');
const chatUrl = Symbol('gatewayChatUrl');

function chatDestination(value) {
  if (typeof value !== 'string' || !value) throw new TypeError('gatewayChatUrl must be a non-empty string');
  if (byteLength(value) > 16384) throw new RangeError('gatewayChatUrl exceeds 16384 bytes');
  let url;
  try { url = new URL(value); } catch { throw new TypeError('gatewayChatUrl must be a valid URL'); }
  if (url.username || url.password || url.hash) throw new TypeError('gatewayChatUrl cannot contain credentials or a fragment');
  if (url.href === generate || url.href === 'https://ai-gateway.vercel.sh/v3/ai/language-model') return url.href;
  if (url.protocol !== 'http:' || !url.port || !['localhost', '127.0.0.1', '[::1]'].includes(url.hostname)) {
    throw new TypeError('gatewayChatUrl must use the canonical Gateway or explicit loopback HTTP');
  }
  return url.href;
}

function serializeCatalog(value) {
  const data = Array.isArray(value) ? value : value?.data;
  if (!Array.isArray(data)) throw new TypeError('modelCatalog must be an array or { data: [...] }');
  if (data.length > 10000) throw new RangeError('modelCatalog exceeds the 10000 entry limit');
  for (const entry of data) {
    if (typeof entry?.id !== 'string' || !entry.id) throw new TypeError('each modelCatalog entry needs a string id');
  }
  let body;
  try { body = JSON.stringify({object:'list', data}); }
  catch { throw new TypeError('modelCatalog must be JSON-serializable'); }
  if (byteLength(body) > 4194304) throw new RangeError('modelCatalog exceeds the 4194304 byte limit');
  return body;
}

// Keep large catalogs in the host, outside the native configuration frame.
export function gatewayOptions(options) {
  const {gatewayChatUrl, modelCatalog} = options;
  if (gatewayChatUrl === undefined && modelCatalog === undefined) return options;
  if (options.provider !== undefined && options.provider !== 'gateway') {
    throw new TypeError('gatewayChatUrl and modelCatalog require the gateway provider');
  }
  const rest = {...options, provider:'gateway'};
  delete rest.gatewayChatUrl;
  delete rest.modelCatalog;
  if (gatewayChatUrl !== undefined) rest[chatUrl] = chatDestination(gatewayChatUrl);
  if (modelCatalog !== undefined) rest[catalogBody] = serializeCatalog(modelCatalog);
  return rest;
}

export function gatewayFetch({[chatUrl]:gatewayChatUrl = generate, [catalogBody]:bodyJSON, ...core}) {
  const key = tokenString(core.apiKey, 'apiKey', true, 'Gateway');
  if (core.baseURL !== undefined) throw new TypeError('gateway uses a fixed endpoint');
  const fetch = core.fetch ?? globalThis.fetch;
  if (typeof fetch !== 'function') throw new TypeError('fetch must be a function');
  const identity = core[credentialSession] ?? {};
  const model = core.model ?? 'google/gemini-4-neon';
  function emit(type, details) {
    try { core.onEvent?.({ type, timestamp: performance.now(), ...details }); } catch {}
  }
  return { ...core, model, apiKey: 'gx-host-credentials', async fetch(endpoint, init) {
    const { method } = init;
    const signal = identity.signal ? AbortSignal.any([identity.signal, init.signal]) : init.signal;
    if (!(method === 'GET' && endpoint === catalog || method === 'POST' && endpoint === generate)) {
      throw new TypeError('unexpected Gateway request destination');
    }
    if (method === 'GET' && bodyJSON !== undefined) {
      return new Response(bodyJSON, {headers:{'content-type':'application/json'}});
    }
    const destination = method === 'POST' ? gatewayChatUrl : endpoint;
    const headers = new Headers(init.headers);
    headers.set('authorization', 'Bearer ' + key);
    const id = core[durableSessionId];
    if (id && endpoint === generate) {
      headers.set('x-session-id', id);
      headers.set('x-session-affinity', id);
      if (/^[a-zA-Z0-9._:-]{1,128}$/.test(id)) headers.set('x-ai-trace-id', id);
    }
    for (let retry = 0; retry < 2; retry++) {
      const attempt = identity.attempt = (identity.attempt ?? 0) + 1;
      const start = performance.now();
      emit('transport.start', { attempt, method, endpoint:destination.split('?')[0], model });
      signal.throwIfAborted();
      let response;
      try {
        response = await fetch(destination, { ...init, signal, headers: new Headers(headers), redirect: 'error' });
      } catch (error) {
        const details = { attempt, elapsedMs: performance.now() - start, error: error instanceof Error ? error.name : 'Error' };
        emit('transport.error', details);
        if (retry || signal.aborted) throw error;
        emit('transport.retry', { ...details, nextAttempt: attempt + 1 });
        signal.throwIfAborted();
        continue;
      }
      const h = response.headers;
      emit('transport.response', {
        attempt, status: response.status, elapsedMs: performance.now() - start,
        requestId: h.get('x-vercel-id'), generationId: h.get('x-generation-id'),
        model: h.get('x-model-id') ?? model, provider: h.get('x-vercel-ai-gateway-provider') ?? h.get('x-ai-gateway-provider'),
      });
      if (!response.ok) return withoutCredentials(response, { accessToken: key });
      if (!response.body || endpoint !== generate || !core.onEvent) return response;
      let totalBytes = 0, last = -Infinity;
      const body = response.body.pipeThrough(new TransformStream({
        transform(bytes, controller) {
          totalBytes += bytes.byteLength;
          const now = performance.now();
          if (bytes.byteLength && now - last >= 250) {
            emit('transport.activity', { attempt, chunkBytes: bytes.byteLength, totalBytes });
            last = now;
          }
          controller.enqueue(bytes);
        },
      }));
      return new Response(body, response);
    }
  }};
}
