// Adapted from vercel-labs/fx. See notices/fx-LICENSE.
import assert from "node:assert/strict";
import test from "node:test";
import { createCredentialMemory, createSubscriptionAuthorizer } from "./subscription.mjs";
import { codexSubscription } from "./chatgpt.mjs";
import { grokSubscription } from "./grok.mjs";
import { googleApiKeySpec } from "./google.mjs";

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
