// Port of the endpoint and catalog cases in fx/sdk/tests/test-{libfx-loader,agent-images}.mjs.
import assert from 'node:assert/strict';
import test from 'node:test';
import { createGxEngine } from './node.mjs';
import * as browser from './browser.mjs';
import { providerFetch } from './provider-fetch.mjs';

const options = { provider:'gateway', apiKey:'fixture', model:'example/model', workspace:'.', stateDir:'.' };
const generate = 'https://ai-gateway.vercel.sh/v4/ai/language-model';
const catalog = 'https://ai-gateway.vercel.sh/coding-agent/v1/models';

test('engine configuration fails before the backend starts', async () => {
  let opened = 0;
  const nativeAddon = {openCore() { opened++; throw new Error('unexpected startup'); }};
  const invalid = [
    ...['', 'invalid', 'https://example.com/chat', 'http://127.0.0.1/chat', 'http://localhost/chat',
      'http://[::1]/chat', 'file:///tmp/server', 'http://localhost:8787/chat#fragment',
      'http://user:password@localhost:8787/chat', 'https://ai-gateway.vercel.sh/v4/ai/language-model?x=1']
      .map(gatewayChatUrl => [{gatewayChatUrl}, TypeError]),
    [{gatewayChatUrl:'http://localhost:8888/'+'é'.repeat(8192)}, RangeError],
    [{modelCatalog:'bad'}, TypeError], [{modelCatalog:[{name:'missing'}]}, TypeError],
    [{modelCatalog:[{id:'x', value:1n}]}, TypeError],
    [{modelCatalog:Array(10001).fill({id:'x'})}, RangeError],
    [{modelCatalog:[{id:'x', value:'é'.repeat(2**21)}]}, RangeError],
    [{env:undefined}, TypeError], [{env:{FX_MODEL:'legacy'}}, TypeError],
  ];
  for (const [extra, type] of invalid) {
    await assert.rejects(createGxEngine({...options, ...extra, backend:'native', nativeAddon}), type);
    await assert.rejects(browser.createGxEngine({...options, ...extra}), type);
  }
  assert.equal(opened, 0);
});

test('only generation is redirected and telemetry omits query strings', async () => {
  for (const url of [generate, generate.replace('/v4/', '/v3/'), 'http://localhost:9090/chat?private=1',
    'http://[::1]:9090/chat', 'http://127.0.0.1:9090/chat']) {
    const calls = [], events = [];
    const host = providerFetch({...options, gatewayChatUrl:url, onEvent:event => events.push(event),
      fetch(endpoint, init) { calls.push([endpoint, init.redirect]); return new Response(); }});
    const signal = new AbortController().signal;
    await host.fetch(catalog, {method:'GET', signal});
    await host.fetch(generate, {method:'POST', signal});
    assert.deepEqual(calls, [[catalog,'error'],[url,'error']]);
    assert.deepEqual(events.filter(e => e.type === 'transport.start').map(e => e.endpoint), [catalog,url.split('?')[0]]);
    await assert.rejects(host.fetch('https://example.com', {method:'POST', signal}), /unexpected Gateway/);
  }
});
