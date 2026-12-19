import { checkGatewayImages } from './gateway-images.mjs';
// Adapted from fx/sdk/tests/test-agent-{request-context,effort,ultrafast-options,transport-retry}.mjs.
// See notices/fx-LICENSE.
import { checkSteering } from './gateway-steering.mjs';
import { checkSignedReplay } from './gateway-signed-replay.mjs';
import assert from 'node:assert/strict';
import { createGxEngine } from '../node.mjs';

export async function checkGatewayHost(options) {
  const id = 'openai/gpt-6.1-sol';
  const apiKey = 'host-only-gateway-key';
  const events = [], bodies = [], requests = [];
  let failOnce = true;
  const base = {
    ...options, provider: 'gateway', apiKey, confirm: () => true,
    onEvent(event) { events.push(event); },
    async fetch(url, init) {
      requests.push([url, init.headers.get('authorization'), init.redirect]);
      if (init.method === 'GET') return Response.json({ object: 'list', data: [{
        id, owned_by: 'openai', type: 'language', tags: ['reasoning'],
        reasoning_options: [{ type: 'effort', values: ['low', 'medium', 'high'] }],
        pricing: { service_tiers: { ultrafast: { input: 0.00006, output: 0.0003 } } },
      }] });
      if (failOnce) {
        failOnce = false;
        throw new TypeError('connection reset');
      }
      const session = init.headers.get('x-session-id');
      assert.ok(session);
      assert.equal(init.headers.get('x-session-affinity'), session);
      assert.equal(init.headers.has('x-vercel-gateway-extended-time'), false);
      bodies.push(JSON.parse(new TextDecoder().decode(init.body)));
      return new Response('data: {"type":"text-delta","delta":"ok"}\n\n' +
        'data: {"type":"finish","finishReason":{"unified":"stop","raw":"stop"},"usage":{"inputTokens":{"total":3},"outputTokens":{"total":2}}}\n\n' +
        'data: [DONE]\n\n', { headers: { 'content-type': 'text/event-stream' } });
    },
  };
  async function prompt(overrides) {
    const engine = await createGxEngine({ ...base, ...overrides });
    try {
      const turn = engine.prompt('say ok');
      let text = '';
      for await (const event of turn) if (event.type === 'text_delta') text += event.delta;
      assert.equal((await turn.result).stopReason, 'end_turn');
      return { checkpoint: await engine.checkpoint(), text };
    } finally { await engine.close(); }
  }

  await assert.rejects(createGxEngine({ ...base, model: id, baseURL: 'https://fixture.invalid' }), /fixed endpoint/);
  const { checkpoint } = await prompt({ model: { id, effort: 'high' } });
  assert.deepEqual(events.filter(e => e.type === 'transport.start').map(e => [e.method, e.attempt]),
    [['GET', 1], ['POST', 1], ['POST', 2]]);
  assert.equal(events.find(e => e.type === 'transport.retry').nextAttempt, 2);
  assert.deepEqual(bodies[0].prompt.filter(m => m.role === 'system'), []);
  await prompt({ model: { id, effort: 'low' }, checkpoint });
  assert.equal(bodies[1].reasoning, 'high');
  assert.equal(bodies[1].prompt.at(-2).providerOptions.openai.reasoningEffortUpdate, 'low');

  const { text } = await prompt({ model: { id, ultrafast: true }, instructions: 'host only' });
  assert.match(text, /^ok\n\nUltrafast was requested/);
  assert.deepEqual(bodies[2].prompt.filter(m => m.role === 'system').map(m => m.content), ['host only']);
  assert.equal(bodies[2].providerOptions.openai.serviceTier, 'ultrafast');
  assert.deepEqual(bodies[2].providerOptions.gateway.only, ['openai']);
  assert.ok(!JSON.stringify(events).includes(apiKey));
  for (const [url, auth, redirect] of requests) {
    assert.ok(['https://ai-gateway.vercel.sh/coding-agent/v1/models',
      'https://ai-gateway.vercel.sh/v4/ai/language-model'].includes(url));
    assert.equal(auth, 'Bearer ' + apiKey);
    assert.equal(redirect, 'error');
  }

  const controller = new AbortController();
  let posts = 0;
  const engine = await createGxEngine({
    ...base, model: id,
    fetch(url, init) {
      if (init.method === 'GET') return base.fetch(url, init);
      posts++;
      throw new TypeError('connection reset');
    },
    onEvent(event) {
      if (event.type === 'transport.retry') controller.abort();
    },
  });
  try {
    const turn = engine.prompt('cancel at retry', { signal: controller.signal });
    assert.equal((await turn.result).stopReason, 'cancelled');
    assert.equal(posts, 1);
  } finally { await engine.close(); }

  // A supplied catalog answers the core locally, including when the JSON
  // is larger than the native addon's configuration frame.
  const entries = [{id, type:'language', tags:['reasoning'], description:'x'.repeat(1100000),
    reasoning_options:[{type:'effort', values:['low','medium','high']}]}];
  for (const modelCatalog of [entries, {data:entries}]) {
    const calls = [];
    const url = 'http://127.0.0.1:8787/chat';
    const before = events.length;
    const result = await prompt({model:{id,effort:'high'}, modelCatalog, gatewayChatUrl:url,
      fetch(endpoint, init) {
        calls.push([endpoint, init.method, init.headers.get('authorization')]);
        return base.fetch('https://ai-gateway.vercel.sh/v4/ai/language-model', init);
      }});
    assert.equal(result.text, 'ok');
    assert.deepEqual(calls, [[url, 'POST', 'Bearer ' + apiKey]]);
    assert.equal(bodies.at(-1).reasoning, 'high');
    assert.deepEqual(events.slice(before).filter(e => e.type === 'transport.start').map(e => e.endpoint), [url]);
  }

  await checkGatewayImages(options);
  await checkSteering(options);
  await checkProviderSearch(options);
  await checkSignedReplay(options);
}

// Adapted from fx/sdk/tests/test-agent-provider-tools.mjs. See notices/fx-LICENSE.
async function checkProviderSearch(host) {
  let modelRequests = 0;
  async function fetch(url, request) {
    if (request.method === 'GET') {
      return Response.json({ object: 'list', data: [{ id: 'provider-tools/model', type: 'language', tags: ['tool-use'] }] });
    }
    const body = new TextDecoder().decode(request.body);
    const tool = JSON.parse(body).tools.find(t => t.type === 'provider');
    assert.match(tool.id, /^gateway\.(exa|perplexity|parallel)_search$/);
    const events = [];
    if (++modelRequests === 1) {
      events.push(
        { type: 'tool-input-start', id: 'search-1', toolName: tool.name },
        { type: 'tool-call', toolCallId: 'search-1', toolName: tool.name, input: { query: 'search' }, providerExecuted: true },
        { type: 'tool-result', toolCallId: 'search-1', result: { results: [{ title: 'Source', url: 'https://example.com', snippet: 'sourced-result' }] } },
      );
    } else {
      assert.match(body, /sourced-result/, 'checkpoint omitted the provider-executed result');
    }
    events.push(
      { type: 'text-delta', delta: modelRequests === 1 ? 'searched' : 'restored' },
      { type: 'finish', finishReason: { unified: 'stop', raw: 'stop' }, usage: { inputTokens: { total: 3 }, outputTokens: { total: 1 } } },
    );
    return new Response(events.map(e => 'data: ' + JSON.stringify(e) + '\n\n').join('') + 'data: [DONE]\n\n',
      { headers: { 'content-type': 'text/event-stream' } });
  }

  const options = checkpoint => ({
    ...host, fetch, checkpoint, provider: 'gateway', confirm: () => true,
    apiKey: 'provider-tools-key', model: 'provider-tools/model',
    tools: [{ name: 'web_search', providerExecuted: true }],
  });
  let agent;
  try {
    agent = await createGxEngine(options());
    const turn = agent.prompt("search the web");
    const events = [];
    for await (const event of turn) events.push(event);
    assert.equal((await turn.result).stopReason, "end_turn");
    assert.equal(events.find((event) => event.type === "tool_start")?.name, "web_search");
    const ended = events.find((event) => event.type === "tool_end");
    assert.equal(ended?.name, "web_search");
    assert.equal(ended?.isError, false);
    assert.ok(ended?.content?.includes("sourced-result"), `unexpected tool_end payload: ${JSON.stringify(ended)}`);
    assert.equal(events.filter((event) => event.type === "text_delta").map((event) => event.delta).join(""), "searched");

    const checkpoint = await agent.checkpoint();
    await agent.close();
    agent = await createGxEngine(options(checkpoint));
    const restored = agent.prompt("use the saved search");
    let restoredText = "";
    for await (const event of restored) if (event.type === "text_delta") restoredText += event.delta;
    assert.equal((await restored.result).stopReason, "end_turn");
    assert.equal(restoredText, "restored");
    assert.equal(modelRequests, 2);
  } finally { await agent?.close(); }
}
