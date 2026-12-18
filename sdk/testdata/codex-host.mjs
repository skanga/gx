// Port of fx/sdk/tests/test-agent-codex.mjs. All requests stay in this fixture.
import assert from 'node:assert/strict';
import { createGxEngine, createGxAgent, memory } from '../node.mjs';

export async function checkCodexHost(options) {
  const saved = [], calls = [], events = [], asked = [];
  const accountId = 'fixture-account';
  const claims = { 'https://api.openai.com/auth': {chatgpt_account_id:accountId} };
  const rotated = 'new-token.' + Buffer.from(JSON.stringify(claims)).toString('base64url') + '.fixture';
  const reply = 'data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message"}}\n\n' +
    'data: {"type":"response.output_text.delta","output_index":0,"delta":"hello"}\n\n' +
    'data: {"type":"response.completed","response":{"status":"completed"}}\n\n';
  const cutoff = 'data: {"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning"}}\n\n' +
    'data: {"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}\n\n';
  const host = {
    ...options, provider:'codex', model:'gpt-5.6-luna',
    credentials(request) {
      asked.push(request);
      return {accountId, accessToken:'original-token', refreshToken:'original-refresh'};
    },
    onCredentials(next, request) { saved.push({next, request}); },
    onEvent(event) { events.push(event); },
    fetch(url, init) {
      if (url === 'https://auth.openai.com/oauth/token') {
        assert.equal(JSON.parse(init.body).refresh_token, 'original-refresh');
        return Response.json({access_token:rotated, refresh_token:'new-refresh', expires_in:86400});
      }
      if (url.startsWith('https://chatgpt.com/backend-api/codex/models?')) {
        return Response.json({models:[{slug:'gpt-5.6-luna', visibility:'list', supported_in_api:true,
          supported_reasoning_levels:[{effort:'low'}], context_window:272000}]});
      }
      assert.equal(url, 'https://chatgpt.com/backend-api/codex/responses');
      calls.push({headers:init.headers, body:JSON.parse(new TextDecoder().decode(init.body))});
      if (calls.length === 1) return Response.json({}, {status:401});
      return new Response(calls.length === 2 ? reply : cutoff, {headers:{'content-type':'text/event-stream'}});
    },
  };
  const agent = createGxAgent({...host, durability:memory()});
  try {
    const turn = agent.session('codex-fixture').prompt('say hello');
    let text = '';
    for await (const event of turn) if (event.type === 'text_delta') text += event.delta;
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.equal(text, 'hello');
    assert.equal(calls.length, 2);
    assert.deepEqual(calls[0].body, calls[1].body);
    assert.equal(calls[0].body.model, 'gpt-5.6-luna');
    assert.equal(calls[0].headers.get('authorization'), 'Bearer original-token');
    assert.equal(calls[1].headers.get('authorization'), 'Bearer ' + rotated);
    for (const {headers} of calls) {
      assert.equal(headers.get('chatgpt-account-id'), accountId);
      assert.equal(headers.get('session-id'), 'codex-fixture');
      assert.equal(headers.get('x-client-request-id'), 'codex-fixture');
    }
    assert.equal(saved.length, 1);
    assert.equal(saved[0].next.refreshToken, 'new-refresh');
    assert.deepEqual(saved[0].request, {provider:'codex',sessionId:'codex-fixture'});
    assert.ok(asked.some(r => r.sessionId === 'codex-fixture'));
    assert.doesNotMatch(JSON.stringify(events), /(?:original|new)-(?:token|refresh)/);
  } finally { await agent.close(); }

  const engine = await createGxEngine(host);
  try {
    const turn = engine.prompt('try again');
    for await (const event of turn) events.push(event);
    assert.equal((await turn.result).stopReason, 'max_output_tokens');
    assert.equal(calls.length, 5);
    assert.match(JSON.stringify(calls[3].body.input), /before any text or tool call/);
    assert.deepEqual(calls.slice(2).map(c => c.body.reasoning?.effort), [undefined, 'low', undefined]);
    assert.match(JSON.stringify(events), /Asking the model to take a smaller step, at low effort/);
  } finally { await engine.close(); }
}
