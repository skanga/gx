import assert from 'node:assert/strict';
import test from 'node:test';
import { listModels } from './node.mjs';

test('listModels returns unique language IDs from one authenticated catalog request', async () => {
  let calls = 0;
  const models = await listModels({ apiKey: 'fixture', fetch: async (url, init) => {
    calls++;
    assert.equal(url, 'https://ai-gateway.vercel.sh/coding-agent/v1/models');
    assert.equal(init.method, 'GET');
    assert.equal(new Headers(init.headers).get('authorization'), 'Bearer fixture');
    return Response.json({ data: [
      { id: 'z', type: 'Language' }, { id: 'a' }, { id: 'z' }, { id: 'picture', type: 'image' },
      null, {}, { id: '' }, { id: 'é'.repeat(513) },
    ] });
  } });
  assert.deepEqual(models, ['a', 'z']);
  assert.equal(calls, 1);
});

test('listModels cancels rejected bodies and validates the catalog before returning IDs', async () => {
  for (const [init, bytes, expected] of [
    [{ status: 503 }, 0, /HTTP 503/],
    [{ headers: { 'content-length': '4194305' } }, 0, /4194304 bytes/],
    [{}, 4194305, /4194304 bytes/],
  ]) {
    let cancelled = false;
    const body = new ReadableStream({
      start(controller) { if (bytes) controller.enqueue(new Uint8Array(bytes)); },
      cancel() { cancelled = true; throw new Error('cleanup error'); },
    });
    await assert.rejects(listModels({ apiKey: 'fixture', fetch: () => new Response(body, init) }), expected);
    assert.equal(cancelled, true);
  }
  await assert.rejects(listModels({}), TypeError);
  await assert.rejects(listModels({ apiKey: 'é'.repeat(32769) }), RangeError);
  const query = response => listModels({ apiKey: 'fixture', fetch: () => response });
  await assert.rejects(query(Response.json({})), TypeError);
  await assert.rejects(query(new Response(Uint8Array.of(0xff))), TypeError);
  await assert.rejects(query(Response.json({ data: Array(10001).fill(null) })), RangeError);
});
