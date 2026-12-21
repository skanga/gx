// Adapted from fx/sdk/tests/test-agent-steering.mjs. See notices/fx-LICENSE.
import assert from 'node:assert/strict';
import { createGxAgent, createGxEngine, memory } from '../node.mjs';

export async function checkSteering(host) {
  let modelRequests = 0;
  const encoder = new TextEncoder();
  const fetch = async (url, init) => {
    if (init.method === 'GET') return Response.json({ object: 'list', data: [{ id: 'steering/model', type: 'language' }] });
    const body = JSON.stringify(JSON.parse(new TextDecoder().decode(init.body)));
    modelRequests++;
    assert.ok(modelRequests <= 5, 'unexpected extra model request');
    if (modelRequests === 2) {
      assert.ok(body.includes('<user_steering>'));
      assert.ok(body.includes('focus on') && body.includes('tests') && body.includes('before'));
    }
    if (modelRequests === 3) {
      assert.ok(body.includes('focus on') && body.includes('tests') && body.includes('after'));
    }
    if (modelRequests === 5) assert.ok(!body.includes('drop this steering'));
    const delta = ['before', 'after', 'restored', 'cancel-start', 'clean'][modelRequests - 1];
    let timer;
    return new Response(new ReadableStream({
      start(controller) {
        controller.enqueue(encoder.encode('data: ' + JSON.stringify({ type: 'text-delta', delta }) + '\n\n'));
        const finish = () => {
          controller.enqueue(encoder.encode('data: {"type":"finish","finishReason":{"unified":"stop","raw":"stop"},"usage":{"inputTokens":{"total":2},"outputTokens":{"total":1}}}\n\ndata: [DONE]\n\n'));
          controller.close();
        };
        if (delta === 'before') timer = setTimeout(finish, 300);
        else if (delta !== 'cancel-start') finish();
        init.signal.addEventListener('abort', () => {
          clearTimeout(timer);
          controller.error(init.signal.reason);
        }, { once: true });
      },
      cancel() { clearTimeout(timer); },
    }), { headers: { 'content-type': 'text/event-stream' } });
  };
  const options = checkpoint => ({
    ...host, fetch, checkpoint, provider: 'gateway', apiKey: 'steering-key', model: 'steering/model',
  });
  let agent;
  try {
    agent = await createGxEngine(options());
    const turn = agent.prompt("start work");
    const events = [];
    let steered = null;
    for await (const event of turn) {
      events.push(event);
      if (!steered && event.type === "text_delta" && event.delta === "before") {
        steered = await turn.steer([
          { type: "text", text: "focus on" },
          { type: "text", text: "tests" },
        ]);
      }
    }
    assert.equal((await turn.result).stopReason, "end_turn");
    assert.deepEqual(
      events.filter((event) => event.type === "text_delta" || event.type === "user_message"),
      [
        { type: "text_delta", delta: "before" },
        // The steer shows where it joined the turn, with its id.
        { type: "user_message", text: "focus on\ntests", id: steered.id },
        { type: "text_delta", delta: "after" },
      ],
    );
    await assert.rejects(turn.steer("too late"), /no prompt is running/);

    const checkpoint = await agent.checkpoint();
    await agent.close();
    agent = await createGxEngine(options(checkpoint));
    const restored = agent.prompt("continue saved work");
    let restoredText = "";
    for await (const event of restored) if (event.type === "text_delta") restoredText += event.delta;
    assert.equal((await restored.result).stopReason, "end_turn");
    assert.equal(restoredText, "restored");

    const cancelled = agent.prompt("cancel this work");
    let cancellationSent = false;
    for await (const event of cancelled) {
      if (!cancellationSent && event.type === "text_delta" && event.delta === "cancel-start") {
        cancellationSent = true;
        await cancelled.steer("drop this steering");
        cancelled.cancel();
      }
    }
    assert.equal((await cancelled.result).stopReason, "cancelled");

    const clean = agent.prompt("start cleanly");
    let cleanText = "";
    for await (const event of clean) if (event.type === "text_delta") cleanText += event.delta;
    assert.equal((await clean.result).stopReason, "end_turn");
    assert.equal(cleanText, "clean");
    assert.equal(modelRequests, 5);
  } finally {
    await agent?.close().catch(() => {});
  }
  await checkToolSteering(host, memory());
}

// Adapted from fx/sdk/tests/test-agent-steering-tool.mjs. See notices/fx-LICENSE.
export async function checkToolSteering(host, durability) {
  const steerText = "Keep it short.";
  const usage = { inputTokens: { total: 1, noCache: 1, cacheRead: 0, cacheWrite: 0 }, outputTokens: { total: 1, text: 1, reasoning: 0 } };

  const sse = (parts) => new Response(new ReadableStream({
    start(controller) {
      for (const part of parts) controller.enqueue(new TextEncoder().encode(`data: ${JSON.stringify(part)}\n\n`));
      controller.close();
    },
  }), { headers: { "content-type": "text/event-stream" } });
  const toolCall = sse([
    { type: "stream-start", warnings: [] },
    { type: "tool-call", toolCallId: "call_wait", toolName: "wait", input: "{}" },
    { type: "finish", finishReason: { unified: "tool-calls", raw: "tool_use" }, usage },
  ]);
  const replyWith = (text) => sse([
    { type: "stream-start", warnings: [] },
    { type: "text-start", id: "t" },
    { type: "text-delta", id: "t", delta: text },
    { type: "text-end", id: "t" },
    { type: "finish", finishReason: { unified: "stop", raw: "end_turn" }, usage },
  ]);

  // Fake gateway: the first model request calls the tool; the next one answers,
  // and says whether the steer was in its request.
  const requests = [];
  const fetchModel = async (input, init) => {
    // The WebAssembly host passes a Request, the native one a URL and init.
    const request = input instanceof Request ? input : new Request(input, init);
    if (!request.url.endsWith("/ai/language-model")) return new Response(JSON.stringify({ data: [] }));
    const body = JSON.parse(await request.text());
    const steered = JSON.stringify(body).includes(steerText);
    requests.push(steered ? "steered" : "plain");
    if (requests.length === 1) return toolCall;
    return replyWith(steered ? "saw the steer" : "no steer");
  };

  // The tool returns the moment the test releases it, which the test does right
  // after steer() resolves.
  let toolStarted;
  const started = new Promise((resolveStarted) => { toolStarted = resolveStarted; });
  let releaseTool;
  const released = new Promise((resolveReleased) => { releaseTool = resolveReleased; });

  let agent;
  try {
    agent = createGxAgent({
      ...host, provider: 'gateway',
      apiKey: "steering-key",
      model: "steering/model",
      fetch: fetchModel,
      durability,
      tools: [{
        name: "wait",
        description: "Waits until the test releases it.",
        idempotent: true,
        inputSchema: { type: "object", properties: {} },
        execute: async () => {
          toolStarted();
          await released;
          return "waited";
        },
      }],
    });
    const session = agent.session();
    const turn = session.prompt("work");
    const events = [];
    let answer = "";
    const reading = (async () => {
      for await (const event of turn) {
        events.push(event);
        if (event.type === "text_delta") answer += event.delta;
      }
    })();
    await Promise.race([started, turn.result.then(result => {
      throw new Error('turn ended before the tool started: ' + JSON.stringify(result));
    })]);
    await session.steer(steerText);
    releaseTool();
    await reading;
    assert.equal((await turn.result).stopReason, "end_turn");
    assert.deepEqual(requests, ["plain", "steered"], "the steer missed the request after the tool");
    assert.equal(answer, "saw the steer");
    assert.ok(events.some((event) => event.type === "user_message" && event.text === steerText), "the turn did not show the steer");
  } finally {
    releaseTool();
    await agent?.close();
  }
}
