// Adapted from vercel-labs/fx. See notices/fx-LICENSE.
const refreshSkewMs = 5 * 60 * 1000;
const maxRememberedCredentials = 256;
const maxErrorBodyBytes = 64 * 1024;

/**
 * A failed response whose body cannot repeat the credentials its request
 * carried. Some servers quote the bearer token back in an error, and the
 * engine shows and saves error details, so this edge, the only code that knows
 * the token, masks it the way fx masks error details from its own providers.
 * JSON is normalized first, so an escaped copy cannot survive.
 */
async function withoutCredentials(response, ...credentials) {
  if (response.status < 400) return response;
  const raw = await boundedText(response, maxErrorBodyBytes);
  let body = raw ?? "Provider error details exceeded the local limit";
  if (raw !== null && /^\s*[[{"]/.test(raw)) {
    try {
      body = JSON.stringify(JSON.parse(raw));
    } catch {
      body = "Provider error details could not be decoded";
    }
  }
  for (const secret of credentials.flatMap(value => [value.accessToken, value.refreshToken])) {
    if (!secret) continue;
    for (const form of new Set([secret, JSON.stringify(secret).slice(1, -1)])) body = body.split(form).join("*".repeat(form.length));
  }
  const headers = new Headers(response.headers);
  headers.delete("content-length");
  headers.delete("content-encoding");
  return new Response(body, { status: response.status, statusText: response.statusText, headers });
}

/** The body as text, or null once it exceeds `limit` bytes. */
async function boundedText(response, limit) {
  if (!response.body) return "";
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let size = 0;
  let text = "";
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return text + decoder.decode();
    size += value.byteLength;
    if (size > limit) {
      await reader.cancel().catch(() => {});
      return null;
    }
    text += decoder.decode(value, { stream: true });
  }
}

/** True when the credentials can and should be refreshed before use. */
export function needsRefresh(credentials, nowMs) {
  return credentials.refreshToken !== undefined &&
    credentials.expiresAt !== undefined &&
    credentials.expiresAt - refreshSkewMs <= nowMs;
}

/** The engine option that carries an agent's `createCredentialMemory()`. */
export const credentialMemory = Symbol.for("gx.credentialMemory");

/**
 * Refresh state for `createSubscriptionAuthorizer()`. An agent gives the same
 * memory to every session's engine, so its sessions refresh an account once.
 */
export function createCredentialMemory() {
  return { descendants: new Map(), refreshing: new Map(), saved: new WeakMap() };
}

/**
 * The fetch edge for subscription requests. `credentials({ provider, sessionId })`
 * supplies credentials; `onCredentials(next, { provider, sessionId })` receives
 * refreshed ones once for each session that uses them, so the host can save them.
 * `refreshLock({ provider, sessionId }, refresh)` runs `refresh` while the host
 * holds a lock on the account, for a host with several servers.
 *
 * Each spec: `{ provider, matches(endpoint), sessionId(headers), normalize(value),
 * refresh(credentials, { fetch, signal }), authorize(headers, endpoint, credentials) }`.
 */
export function createSubscriptionAuthorizer(specs, { credentials, onCredentials, refreshLock, fetch, now = Date.now, memory = createCredentialMemory() }) {
  if (typeof credentials !== "function") throw new TypeError("a subscription provider needs a credentials() function");
  if (onCredentials !== undefined && typeof onCredentials !== "function") {
    throw new TypeError("onCredentials must be a function");
  }
  if (refreshLock !== undefined && typeof refreshLock !== "function") {
    throw new TypeError("refreshLock must be a function");
  }
  // Each access token the host supplied maps to the newest credentials refreshed
  // from it, so a host that has not saved a rotation yet never spends the old
  // refresh token twice. Engines that share `memory` share this.
  const { descendants, refreshing, saved } = memory;
  const keyOf = (spec, token) => `${spec.provider}\u0000${token}`;

  const remember = (spec, supplied, next) => {
    const key = keyOf(spec, supplied.accessToken);
    descendants.delete(key);
    descendants.set(key, next);
    if (descendants.size > maxRememberedCredentials) descendants.delete(descendants.keys().next().value);
  };

  // A host that keeps credentials per session must also save a rotation that
  // another session's request made.
  const savedBy = (next) => {
    let sessions = saved.get(next);
    if (!sessions) saved.set(next, (sessions = new Map()));
    return sessions;
  };
  const save = async (spec, next, sessionId) => {
    if (!onCredentials) return;
    const sessions = savedBy(next);
    if (!sessions.has(sessionId)) {
      const writing = Promise.resolve().then(() => onCredentials(next, { provider: spec.provider, sessionId }));
      sessions.set(sessionId, writing);
      writing.catch(() => sessions.delete(sessionId));
    }
    await sessions.get(sessionId);
  };

  const redeem = async (spec, supplied, current, sessionId, signal) => {
    if (refreshLock) {
      // Another server may have refreshed and saved them while this one waited.
      const latest = spec.normalize(await credentials({ provider: spec.provider, sessionId }));
      if (latest.accessToken !== current.accessToken && latest.accessToken !== supplied.accessToken && !needsRefresh(latest, now())) {
        remember(spec, supplied, latest);
        savedBy(latest).set(sessionId, Promise.resolve());
        return latest;
      }
    }
    const next = await spec.refresh(current, { fetch, signal });
    remember(spec, current, next);
    remember(spec, supplied, next);
    await save(spec, next, sessionId);
    return next;
  };

  // With `refreshLock`, the host holds a lock on the account while the refresh
  // runs, so its servers refresh one at a time.
  const locked = async (spec, supplied, current, sessionId, signal) => {
    let next;
    await refreshLock({ provider: spec.provider, sessionId }, async () => {
      next = await redeem(spec, supplied, current, sessionId, signal);
    });
    if (next === undefined) throw new Error("refreshLock must run and await the refresh it is given");
    return next;
  };

  const refresh = async (spec, supplied, current, sessionId, signal) => {
    const key = keyOf(spec, current.refreshToken);
    let task = refreshing.get(key);
    if (!task) {
      task = (refreshLock ? locked : redeem)(spec, supplied, current, sessionId, signal).finally(() => refreshing.delete(key));
      refreshing.set(key, task);
    }
    const next = await task;
    if (sessionId !== undefined) await save(spec, next, sessionId);
    return next;
  };

  const current = async (spec, sessionId, signal) => {
    const supplied = spec.normalize(await credentials({ provider: spec.provider, sessionId }));
    let best = supplied;
    const seen = new Set();
    while (!seen.has(best.accessToken)) {
      seen.add(best.accessToken);
      const newer = descendants.get(keyOf(spec, best.accessToken));
      if (!newer) break;
      best = newer;
    }
    const used = needsRefresh(best, now()) ? await refresh(spec, supplied, best, sessionId, signal) : best;
    if (used !== supplied) await save(spec, used, sessionId);
    return { supplied, used };
  };

  const withCredentials = (spec, endpoint, init, used) => {
    const headers = new Headers(init.headers);
    spec.authorize(headers, endpoint, used);
    return { ...init, headers };
  };

  return {
    /** The spec that authorizes requests to `endpoint` (origin and path), if any. */
    specFor(endpoint) {
      let url;
      try { url = new URL(endpoint); } catch { return undefined; }
      if (url.username || url.password) return undefined;
      return specs.find(spec => spec.matches(url.origin + url.pathname));
    },
    /** Sends one request with credentials, refreshing once after a 401. */
    async fetch(spec, endpoint, hostFetch, input, init = {}) {
      // Resolve the actual destination before consulting the host for secrets.
      const url = new URL(input);
      const target = url.origin + url.pathname;
      const expected = new URL(endpoint);
      if (!specs.includes(spec) || url.username || url.password || target !== expected.origin + expected.pathname || !spec.matches(target)) {
        throw new TypeError("request destination does not match the credential provider");
      }
      // Freeze the URL before any host callback or other asynchronous work.
      input = url.href;
      endpoint = target;
      init = { ...init, headers: new Headers(init.headers), redirect: "error" };
      const sessionId = spec.sessionId(init.headers) || undefined;
      const { used } = await current(spec, sessionId, init.signal);
      const response = await hostFetch(input, withCredentials(spec, endpoint, init, used));
      if (response.status !== 401 || used.refreshToken === undefined) return withoutCredentials(response, used);
      await response.body?.cancel().catch(() => {});
      // Another request may have replaced these credentials while this one was
      // out. Only a rejection of the newest ones spends a refresh token.
      const latest = await current(spec, sessionId, init.signal);
      const next = latest.used.accessToken !== used.accessToken
        ? latest.used
        : await refresh(spec, latest.supplied, used, sessionId, init.signal);
      return withoutCredentials(await hostFetch(input, withCredentials(spec, endpoint, init, next)), next, used);
    },
  };
}
