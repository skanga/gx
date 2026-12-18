import { withoutCredentials } from './subscription.mjs';
import { tokenString } from './credentials.mjs';
import { credentialSession, durableSessionId } from './shared-engine.mjs';

const catalog = 'https://ai-gateway.vercel.sh/coding-agent/v1/models';
const generate = 'https://ai-gateway.vercel.sh/v4/ai/language-model';

export function gatewayFetch(core) {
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
      emit('transport.start', { attempt, method, endpoint, model });
      signal.throwIfAborted();
      let response;
      try {
        response = await fetch(endpoint, { ...init, signal, headers: new Headers(headers), redirect: 'error' });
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
