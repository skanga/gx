// Adapted from fx/sdk/tests/test-agent-summary-signed-replay.mjs. See notices/fx-LICENSE.
import assert from 'node:assert/strict';
import { createGxAgent, memory } from '../node.mjs';

// Claude binds signed reasoning to the prefix that produced it. Use large
// replies to force compaction and check both requests following the summary.
const model = "anthropic/claude-opus-5.5";
const catalog = { object: "list", data: [{ id: model, type: "language", tags: ["tool-use", "reasoning"], context_window: 200_000, max_tokens: 8192 }] };
const encoded = new TextEncoder();
const signature = /SIG_[A-Za-z0-9_]+/g;

function sse(events) {
  return new Response(new ReadableStream({
    start(controller) {
      for (const event of events) controller.enqueue(encoded.encode(`data: ${JSON.stringify(event)}\n\n`));
      controller.enqueue(encoded.encode("data: [DONE]\n\n"));
      controller.close();
    },
  }), { status: 200, headers: { "content-type": "text/event-stream" } });
}

// A message as the provider compares it, without the cache markers that move
// from one request to the next.
function withoutOptions(value) {
  if (Array.isArray(value)) return value.map(withoutOptions);
  if (value === null || typeof value !== "object") return value;
  return Object.fromEntries(Object.entries(value).filter(([name]) => name !== "providerOptions").map(([name, inner]) => [name, withoutOptions(inner)]));
}

function mockGateway() {
  const requests = [];
  const prefixes = new Map();
  const refused = [];
  let turn = 0;
  const fetch = async (_url, init = {}) => {
    if (String(init.method ?? "GET").toUpperCase() === "GET") return Response.json(catalog);
    const text = new TextDecoder().decode(init.body);
    const body = JSON.parse(text);
    const summary = text.includes("Summarize the work in");
    // Each request records the replies Claude had signed when it was sent.
    requests.push({ summary, compacted: !summary && JSON.stringify(body.prompt).includes("<compacted_conversation>"), signedBefore: turn, body });
    const usage = { inputTokens: { total: Math.ceil(text.length / 4) }, outputTokens: { total: 5 } };
    if (summary) {
      return sse([
        { type: "text-delta", id: "summary", delta: "Facts:\n- F1: the user asked for six numbered turns." },
        { type: "finish", finishReason: { unified: "stop", raw: "stop" }, usage },
      ]);
    }
    // Claude refuses a signed block sent after other messages than the ones
    // it was written after.
    for (const [index, message] of body.prompt.entries()) {
      for (const name of JSON.stringify(message).match(signature) ?? []) {
        const prefix = JSON.stringify(withoutOptions(body.prompt.slice(0, index)));
        if (!prefixes.has(name)) prefixes.set(name, prefix);
        else if (prefixes.get(name) !== prefix) {
          refused.push(`request ${requests.length}: ${name} at prompt.${index}`);
          return Response.json({ error: { type: "invalid_request_error", message: `messages.${index}: Invalid signature in thinking block` } }, { status: 400 });
        }
      }
    }
    turn += 1;
    const id = `reasoning_${turn}`;
    return sse([
      { type: "reasoning-start", id },
      { type: "reasoning-delta", id, delta: `Thinking about turn ${turn}.` },
      { type: "reasoning-end", id, providerMetadata: { anthropic: { signature: `SIG_s${turn}` } } },
      { type: "text-delta", id: "answer", delta: `Turn ${turn} done.\n${"alpha beta gamma delta sample line\n".repeat(600)}` },
      { type: "finish", finishReason: { unified: "stop", raw: "stop" }, usage },
    ]);
  };
  return { requests, refused, fetch };
}

export async function checkSignedReplay(options) {
  const gateway = mockGateway();
  const agent = createGxAgent({
    ...options, provider: 'gateway', confirm: () => true,
    durability: memory(),
    model,
    apiKey: "sdk-summary-signed-replay-test-key",
    fetch: gateway.fetch,
    instructions: "Answer in one line.",
  });
  const results = [];
  try {
    let sessionId;
    for (let turn = 1; turn <= 48 && !gateway.requests.some((request) => request.compacted); turn += 1) {
      const prompt = agent.session(sessionId).prompt(`TURN ${turn} Continue.`);
      sessionId = (await prompt.accepted).sessionId;
      for await (const _ of prompt) {}
      results.push((await prompt.result).stopReason);
    }
    // The next Claude turn after the summary.
    const prompt = agent.session(sessionId).prompt("TURN AFTER Continue.");
    for await (const _ of prompt) {}
    results.push((await prompt.result).stopReason);
  } finally {
    await agent.close();
  }

  const after = gateway.requests.filter((request) => request.compacted);
  assert.ok(after.length >= 2, `two Claude requests follow the summary: ${gateway.requests.length} requests, ${after.length} after it`);
  for (const [index, request] of after.entries()) {
    const conversation = request.body.prompt.filter((message) => message.role !== "system");
    assert.ok(JSON.stringify(conversation[0]).includes("<compacted_conversation>"), `request ${index + 1} after the summary starts with it`);
    const kept = conversation.slice(1).flatMap((message) => JSON.stringify(message).match(signature) ?? []);
    const signedBeforeSummary = (name) => Number(name.slice("SIG_s".length)) <= after[0].signedBefore;
    assert.deepEqual(kept.filter(signedBeforeSummary), [], `request ${index + 1} after the summary sends no turn Claude signed before it`);
  }
  assert.deepEqual(gateway.refused, [], "Claude accepts every request");
  assert.deepEqual(results, results.map(() => "end_turn"), "every turn ends");
}
