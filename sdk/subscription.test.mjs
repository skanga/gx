// Adapted from vercel-labs/fx. See notices/fx-LICENSE.
import assert from "node:assert/strict";
import test from "node:test";
import { createCredentialMemory, createSubscriptionAuthorizer } from "./subscription.mjs";
import { codexSubscription } from "./chatgpt.mjs";
import { grokSubscription } from "./grok.mjs";
import { googleApiKeySpec } from "./google.mjs";
import { customProviderDefinition, customProviderSpec } from "./custom-provider.mjs";

const codex = "https://chatgpt.com/backend-api/codex/responses";
const google = "https://generativelanguage.googleapis.com/v1beta/interactions";
const grok = "https://cli-chat-proxy.grok.com/v1";

test("attaches credentials only to the provider's exact destination", async () => {
  const specs = [codexSubscription, grokSubscription, googleApiKeySpec(() => "session")];
  const seen = [];
  const auth = createSubscriptionAuthorizer(specs, {
    credentials(request) {
      seen.push(request);
      return request.provider === "google" ? { apiKey: "host-key" } : { accessToken: "access", accountId: "account" };
    },
  });
  for (const [url, provider, header, value] of [
    [google + "?alt=sse", "google", "x-goog-api-key", "host-key"],
    [codex, "codex", "chatgpt-account-id", "account"],
    [grok + "/responses?stream=true", "grok", "x-grok-user-id", "account"],
    [grok + "/models", "grok", "x-userid", "account"],
    ["https://api.x.ai/v1/language-models", "grok", "authorization", "Bearer access"],
  ]) {
    const spec = auth.specFor(url);
    const headers = { "session-id": "session", "x-grok-conv-id": "session" };
    const res = await auth.fetch(spec, url, (input, init) => {
      assert.equal(input, url);
      assert.equal(init.redirect, "error");
      assert.equal(init.headers.get(header), value);
      assert.equal(init.headers.get("X-XAI-Token-Auth"), url.startsWith(grok) ? "xai-grok-cli" : null);
      assert.equal(init.headers.get("x-grok-client-version"), url.startsWith(grok) ? "1.0.92" : null);
      assert.equal(init.headers.get("x-authenticateresponse"), url.startsWith(grok + "/responses") ? "authenticate-response" : null);
      assert.equal(init.headers.get("authorization"), provider === "google" ? null : "Bearer access");
      return new Response("ok");
    }, url, { headers });
    assert.equal(await res.text(), "ok");
    assert.deepEqual(seen.at(-1), { provider, sessionId: "session" });
    assert.equal(headers[header], undefined);
  }
  const prior = seen.length;
  for (const url of [google + "/extra", google.replace("https:", "http:"), google.replace(".com", ".com.invalid")]) {
    assert.equal(auth.specFor(url), undefined);
    await assert.rejects(auth.fetch(specs[2], google, assert.fail, url), /destination/);
  }
  assert.equal(seen.length, prior);
});

test("a rejected Gemini key is masked and never refreshed", async () => {
  const key = "quoted-key";
  const spec = googleApiKeySpec(() => "session");
  const auth = createSubscriptionAuthorizer([spec], { credentials: () => ({ apiKey: key }) });
  let calls = 0;
  const res = await auth.fetch(spec, google, () => {
    calls++;
    return new Response('{"error":"\\u0071uoted-key"}', { status: 401 });
  }, google);
  assert.equal(calls, 1);
  assert.equal(res.status, 401);
  assert.equal(JSON.parse(await res.text()).error, "*".repeat(key.length));
  assert.throws(() => spec.normalize({ accessToken: "unsupported" }), /only the Gemini API key/);
});

test("shared engines refresh once and persist the rotation for each session", async () => {
  let refreshes = 0;
  const saved = [];
  const spec = { ...codexSubscription, async refresh() {
    refreshes++;
    await new Promise(resolve => setTimeout(resolve, 5));
    return { accessToken: "current", refreshToken: "next", accountId: "id" };
  } };
  const memory = createCredentialMemory();
  const options = {
    memory,
    credentials: () => ({ accessToken: "old", refreshToken: "refresh", expiresAt: 0, accountId: "id" }),
    onCredentials: (next, request) => { saved.push([next.accessToken, request.sessionId]); },
  };
  const send = async (id) => {
    const auth = createSubscriptionAuthorizer([spec], options);
    await auth.fetch(spec, codex, (_input, init) => {
      assert.equal(init.headers.get("authorization"), "Bearer current");
      return new Response();
    }, codex, { headers: { "session-id": id } });
  };
  await Promise.all([send("a"), send("b"), send("a")]);
  await send("b");
  assert.equal(refreshes, 1);
  assert.deepEqual(saved.sort(), [["current", "a"], ["current", "b"]]);
});

test("rechecks credentials after acquiring the host lock and retries a 401 once", async () => {
  const spec = { ...codexSubscription, refresh: assert.fail };
  let locked = false;
  const auth = createSubscriptionAuthorizer([spec], {
    credentials: () => ({ accessToken: locked ? "fresh" : "old", refreshToken: "rt", accountId: "id" }),
    refreshLock: async (_request, redeem) => { locked = true; await redeem(); },
  });
  const tokens = [];
  const res = await auth.fetch(spec, codex, (_input, init) => {
    tokens.push(init.headers.get("authorization"));
    return new Response("rejected fresh and old", { status: 401 });
  }, codex);
  assert.deepEqual(tokens, ["Bearer old", "Bearer fresh"]);
  assert.equal(await res.text(), "rejected ***** and ***");
});

test("a failed host write can persist the same rotation on the next request", async () => {
  let rotations = 0;
  let writes = 0;
  const spec = { ...codexSubscription, async refresh() {
    rotations++;
    return { accessToken: "updated", accountId: "id" };
  } };
  const auth = createSubscriptionAuthorizer([spec], {
    credentials: () => ({ accessToken: "expired", refreshToken: "rotate", expiresAt: 0, accountId: "id" }),
    onCredentials() { if (++writes === 1) throw new Error("storage unavailable"); },
  });
  await assert.rejects(auth.fetch(spec, codex, assert.fail, codex), /storage unavailable/);
  const response = await auth.fetch(spec, codex, () => new Response("ok"), codex);
  assert.equal(await response.text(), "ok");
  assert.equal(writes, 2);
  assert.equal(rotations, 1);
});

test("custom OpenAI-compatible providers authorize only their chat endpoint", async () => {
  const definition = customProviderDefinition({
    name: "local", baseUrl: "http://127.0.0.1:8080/v1/",
    models: { fixture: { contextWindow: 8192, maxOutputTokens: 1024, supportsToolUse: true } },
    titleModel: "fixture",
  });
  const url = "http://127.0.0.1:8080/v1/chat/completions";
  assert.equal(definition.chatUrl, url);
  assert.deepEqual(JSON.parse(definition.json).local, {
    protocol: "openai-chat-completions", base_url: "http://127.0.0.1:8080/v1/",
    auth: { type: "none" }, title_model: "fixture",
    model_metadata: { fixture: { context_window: 8192, max_output_tokens: 1024, supports_tool_use: true } },
  });
  const spec = customProviderSpec(definition, () => "session");
  const auth = createSubscriptionAuthorizer([spec], {
    credentials(req) { assert.deepEqual(req, { provider: "local", sessionId: "session" }); return { apiKey: "local-key" }; },
  });
  assert.equal(auth.specFor(new URL(url + "?stream=true")), spec);
  for (const other of [url + "/extra", url.replace(":8080", ":8081"), url.replace("/chat/completions", "/models")]) {
    assert.equal(auth.specFor(other), undefined);
    await assert.rejects(auth.fetch(spec, url, assert.fail, other), /destination/);
  }
  const response = await auth.fetch(spec, url, (_input, init) => {
    assert.equal(init.headers.get("authorization"), "Bearer local-key");
    return new Response("bad local-key", { status: 403 });
  }, url);
  assert.equal(await response.text(), "bad *********");
});

test("custom provider settings preserve arbitrary model IDs and reject invalid definitions", () => {
  const provider = { name: "custom", baseUrl: "https://models.example/v1" };
  const models = JSON.parse('{"__proto__":{"supportsVision":true}}');
  const def = customProviderDefinition({ ...provider, models });
  assert.deepEqual(JSON.parse(def.json).custom.model_metadata["__proto__"], { supports_vision: true });
  for (const invalid of [
    { ...provider, name: "CoDeX" }, { ...provider, baseUrl: "http://models.example" },
    { ...provider, baseUrl: "https://user:pass@models.example" },
    { ...provider, modelDefaults: { constructor: false } },
    { ...provider, models: { first: { contextWindow: 10, maxOutputTokens: 10 } } },
  ]) assert.throws(() => customProviderDefinition(invalid));
});

test("hosts can normalize subscription credentials using the public helpers", async () => {
  const { jwtClaims, normalizeCredentials, tokenString } = await import("./subscription.mjs");
  const chat = await import("./chatgpt.mjs");
  const grok = await import("./grok.mjs");
  const claims = { sub: "grok-user", exp: 123, "https://api.openai.com/auth": { chatgpt_account_id: "chat-user" } };
  const accessToken = "header." + Buffer.from(JSON.stringify(claims)).toString("base64url") + ".fixture";
  assert.deepEqual(jwtClaims(accessToken), claims);
  assert.equal(jwtClaims("opaque"), null);
  assert.throws(() => tokenString("", "accessToken", true, "fixture"), TypeError);
  assert.equal(tokenString(undefined, "refreshToken", false, "fixture"), undefined);
  assert.deepEqual(normalizeCredentials({ accessToken }, { label: "fixture", accountClaim: c => c.sub }),
    { accessToken, accountId: "grok-user", expiresAt: 123000 });
  assert.equal(chat.normalizeChatgptCredentials({ accessToken }).accountId, "chat-user");
  assert.equal(grok.normalizeGrokCredentials({ accessToken }).accountId, "grok-user");
  assert.equal(chat.refreshChatgptCredentials, codexSubscription.refresh);
  assert.equal(grok.refreshGrokCredentials, grokSubscription.refresh);
  assert.equal(chat.chatgptIssuer, "https://auth.openai.com");
  assert.ok(chat.chatgptClientId && grok.grokClientId);
  assert.equal(await grok.grokAccountId(accessToken, { fetch: async (url, init) => {
    assert.equal(url, grok.grokIssuer + "/oauth2/userinfo");
    assert.equal(init.headers.authorization, "Bearer " + accessToken);
    return Response.json({ sub: "grok-user" });
  }}), "grok-user");
});

test('Codex host callbacks stay outside core options and reject alternate destinations', async () => {
  const {providerFetch} = await import('./provider-fetch.mjs');
  let reads = 0;
  const options = {
    provider:'codex', model:'fixture',
    credentials() { reads++; throw new Error('unexpected credential request'); },
    fetch() { throw new Error('unexpected fetch'); },
  };
  assert.throws(() => providerFetch({...options, apiKey:'fixture'}), /apiKey/);
  assert.throws(() => providerFetch({...options, baseURL:'https://fixture.invalid'}), /baseURL/);
  assert.throws(() => providerFetch({...options, model:undefined}), /needs a model/);
  assert.throws(() => providerFetch({...options, credentials:'invalid'}), /credentials/);
  const core = providerFetch(options);
  assert.equal(core.credentials, undefined);
  assert.throws(() => core.fetch('https://fixture.invalid/backend-api/codex/responses', {}), /destination/);
  assert.equal(reads, 0);
});
