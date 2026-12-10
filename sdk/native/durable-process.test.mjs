import assert from 'node:assert/strict';
import { fork } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, readFile, rm } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { createGxAgent, memory } from '../node.mjs';

for (const signal of ['SIGTERM', 'SIGKILL']) {
  test('local durable session recovers from ' + signal, {timeout: 60000}, async t => {
    const directory = await mkdtemp(join(tmpdir(), 'gx-durable-process-'));
    const requests = [];
    const server = createServer(async (req, res) => {
      if (req.method === 'GET') {
        res.writeHead(200, {'content-type': 'application/json'});
        res.end(JSON.stringify({data: [{id: 'fixture'}]}));
        return;
      }
      const chunks = [];
      for await (const chunk of req) chunks.push(chunk);
      const { messages } = JSON.parse(Buffer.concat(chunks));
      requests.push(messages);
      const answered = messages.some(message => message.role === 'tool');
      const delta = answered ? {content: 'Done.'} : {
        tool_calls: [{index: 0, id: 'marker', type: 'function', function: {name: 'record', arguments: '{}'}}],
      };
      const frame = {choices: [{delta, finish_reason: answered ? 'stop' : 'tool_calls'}]};
      res.writeHead(200, {'content-type': 'text/event-stream'});
      res.end('data: ' + JSON.stringify(frame) + '\n\ndata: [DONE]\n\n');
    });
    const workers = new Set();
    t.after(async () => {
      for (const child of workers) child.kill('SIGKILL');
      server.closeAllConnections();
      await new Promise(resolve => server.close(resolve));
      await rm(directory, {recursive: true, force: true});
    });
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    const url = 'http://127.0.0.1:' + server.address().port + '/v1';
    async function run(stage) {
      const worker = fork(new URL('../testdata/durable-process.mjs', import.meta.url), [stage, directory, url], {
        stdio: ['ignore', 'pipe', 'pipe', 'ipc'], execArgv: [],
      });
      workers.add(worker);
      let output = '';
      for (const stream of [worker.stdout, worker.stderr]) stream.on('data', data => { output += data; });
      if (stage === 'start') worker.on('message', message => { if (message.running) worker.kill(signal); });
      const [code, stoppedBy] = await once(worker, 'close');
      workers.delete(worker);
      if (stage === 'start') assert.equal(stoppedBy, signal, output);
      else assert.equal(code, 0, output);
    }
    await run('start');
    await run('resume');
    assert.equal(await readFile(join(directory, 'effects'), 'utf8'), 'recorded\n');
    assert.equal(requests.length, 2);
    const receipt = requests[1].find(message => message.role === 'tool');
    assert.match(receipt.content, /may have partly run/);
  });
}

test('a durable checkpoint reports when a host tool stops being idempotent', {timeout: 30000}, async t => {
  const directory = await mkdtemp(join(tmpdir(), 'gx-durable-schema-'));
  t.after(() => rm(directory, {recursive: true, force: true}));
  const server = createServer(async (req, res) => {
    req.resume();
    if (req.method === 'GET') {
      res.setHeader('content-type', 'application/json');
      res.end(JSON.stringify({data: [{id: 'fixture'}]}));
      return;
    }
    res.setHeader('content-type', 'text/event-stream');
    res.end('data: {"choices":[{"delta":{"content":"Done."},"finish_reason":"stop"}]}\n\ndata: [DONE]\n\n');
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => {
    server.closeAllConnections();
    return new Promise(resolve => server.close(resolve));
  });
  const durability = memory();
  const events = [];
  for (const [index, idempotent] of [true, false, false].entries()) {
    const start = events.length;
    const agent = createGxAgent({
      nativeAddon: process.env.GX_NATIVE_ADDON, workspace: directory, stateDir: join(directory, 'profile'),
      model: 'fixture', apiKey: 'fixture', baseURL: 'http://127.0.0.1:' + server.address().port + '/v1',
      durability, handOffOnSigterm: false, onEvent: event => events.push(event),
      tools: {lookup: {description: 'Lookup', inputSchema: {type: 'object'}, idempotent, execute() {}}},
    });
    try {
      const result = await agent.session('schema-change').prompt('x'.repeat(96 * 1024)).result;
      assert.equal(result.stopReason, 'end_turn', JSON.stringify(result.error));
    } finally { await agent.close(); }
    assert.ok(events.slice(start).some(event => event.type === 'checkpoint.save'), 'session saved a checkpoint');
    const changed = events.filter(event => event.type === 'checkpoint.mismatch');
    assert.deepEqual(changed.map(event => event.changed), index === 0 ? [] : [['toolSchemaHash']]);
    if (index === 1) assert.equal(changed[0].sessionId, 'schema-change');
  }
});
