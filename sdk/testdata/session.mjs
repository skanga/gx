import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFile, unlink, writeFile } from 'node:fs/promises';
import { join } from 'node:path';
import { Socket } from 'node:net';
import { Duplex } from 'node:stream';
import { createMemoryPersistence, FxFencedError } from '../journal.mjs';
import { connectEngine } from '../node-engine.mjs';

const [workspace, sessionId, scenario] = process.argv.slice(2);
const readable = new Socket({ fd: 3, readable: true, writable: false });
const writable = new Socket({ fd: 4, readable: false, writable: true });
writable.once('finish', () => writable.destroy());
let approvals = 0, turn, abortOnSend, pressure;
const sent = [];
let imageFrame;
let runningCalls, resize, storeImage;
const secondRead = Promise.withResolvers();
const releaseStore = Promise.withResolvers();
const batches = [];
const hostTrace = [];
async function journalOptions() {
  if (!scenario.startsWith('journal')) return {};
  const fixture = name => readFile(new URL('../../internal/session/testdata/' + name, import.meta.url));
  const opts = {tools: {lookup: {description: 'Saved lookup', inputSchema: {type: 'object'},
    execute() { assert.fail('saved lookup ran again'); }}}};
  const inputEnd = {journalAccepted: 5, journalPlaced: 6, journalFollowUp: 10}[scenario];
  if (inputEnd) {
    const events = JSON.parse(await fixture('journal-queued-inputs.json')).slice(0, inputEnd);
    opts.journalRecords = [Buffer.from(JSON.stringify({format: 'libfx-journal-v1', events}))];
    return opts;
  }
  if (scenario !== 'journalFull') {
    opts.journalSnapshot = await fixture(scenario === 'journalSnapshot' ? 'journal-open-two.fxsn' : 'journal-closed-one.fxsn');
  }
  if (scenario !== 'journalSnapshot') {
    const events = JSON.parse(await fixture('journal-lookup.json'));
    const range = { journalIntent: [4, 7], journalResult: [4, 8], journalFull: [0, 10] }[scenario];
    async function* journalPages() {
      // A store can include part of the snapshot prefix in its first page.
      const start = scenario === 'journalResult' ? 0 : range[0];
      for (const event of events.slice(start, range[1])) {
        yield {cursor: String(event.seq), data: Buffer.from(JSON.stringify({format: 'libfx-journal-v1', events: [event]}))};
      }
    }
    opts.journalRecords = journalPages();
  }
  return opts;
}
const memory = createMemoryPersistence();
const journalEvents = () => memory.records.flatMap(r => JSON.parse(Buffer.from(r.data)).events);
const persistence = {
  load: async () => {
    if (scenario === 'reopenFollowUp') {
      await memory.append({expected:null, idempotencyKey:'seed', data:await readFile(join(workspace,'cancel-follow-up.json'))});
    }
    if (scenario === 'reopenHistory') {
      await memory.append({expected:null, idempotencyKey:'seed', data:await readFile(join(workspace,'compacted-journal.json'))});
    }
    if (scenario === 'restoreAutoYield') {
      const {cursor} = await memory.append({expected:null, idempotencyKey:'prefix', data:Buffer.alloc(0)});
      await memory.saveCheckpoint({through:cursor, data:await readFile(join(workspace,'yielded.fxsn'))});
    }
    if (['resumeWrites','resumeDelta'].includes(scenario)) {
      const prior = JSON.parse(await readFile(join(workspace, 'gx-journal.json')));
      const end = prior.events.findLastIndex(e => scenario === 'resumeDelta' ? e.type === 'turn_progress' : e.type === 'tool_result');
      if (scenario === 'resumeDelta') assert.ok(prior.events[end].base > 0);
      prior.events = prior.events.slice(0, end + 1);
      await memory.append({expected:null, idempotencyKey:'seed', data:Buffer.from(JSON.stringify(prior))});
    }
    if (scenario === 'reopenWrites') return {journal: [{cursor: 'prior', data: await readFile(join(workspace, 'gx-journal.json'))}]};
    return memory.load();
  },
  saveCheckpoint: input => memory.saveCheckpoint(input),
  append: async input => {
    const events = JSON.parse(Buffer.from(input.data)).events;
    batches.push({types:events.map(e => e.type), barrier:input.barrier});
    if (scenario === 'hostTools' && events.some(e => e.type === 'tool_result')) {
      await releaseStore.promise;
    }
    if (scenario === 'fencedProgress' && events.some(e => e.type === 'turn_progress' && e.base)) {
      assert.equal(input.barrier, false);
      await releaseStore.promise;
      throw new FxFencedError('background writer lost its lease');
    }
    if (['fencedWrite', 'fencedFile'].includes(scenario) && events.some(e => e.type === 'tool_intent')) throw new FxFencedError('writer lost its lease');
    return memory.append(input);
  },
};
const engine = await connectEngine(Duplex.from({ readable, writable }), {
  ...await journalOptions(),
  ...(scenario === 'storedJournal' && {journalRecords: [await readFile(join(workspace,'named-journal.json'))]}),
  ...(['hostTools','autoYield'].includes(scenario) && { checkpointAfterBytes: 0 }),
  ...(['cancelFollowUp','reopenFollowUp','store','compactHistory','reopenHistory','fencedFile','fencedProgress'].includes(scenario) && { persistence }),
  ...(['hostTools','fencedWrite','reopenWrites','resumeWrites','resumeDelta','autoYield','restoreAutoYield'].includes(scenario) && { persistence,
    tools: {
      read: { description: 'Concurrent reads', inputSchema: { type: 'object' }, idempotent: true,
        async execute({ index }) {
          assert.ok(journalEvents().some(e => e.type === "tool_intent" && e.data.some(c => c.id === "r"+index)));
          if (index === 3) assert.ok(hostTrace.includes('write-end'));
          if (index === 0) await secondRead.promise;
          hostTrace.push(index);
          if (index === 1) secondRead.resolve();
          if (index === 3 && scenario === 'hostTools') throw new Error('');
          return 'read-' + index;
        } },
      write: { description: 'Writer', inputSchema: { type: 'object' }, idempotent: true, writes: true,
        async execute() {
          assert.deepEqual(hostTrace, [1, 0]);
          await new Promise(resolve => setImmediate(resolve));
          if (scenario === 'autoYield') await turn.yield();
          hostTrace.push('write-end');
          return 'written';
        } },
      read_file: { description: 'Test host reader', inputSchema: { type: 'object', properties: { value: { type: 'integer' } } },
      execute({ value }, options) {
        assert.equal(options.sessionId, engine.sessionId);
        assert.equal(options.executionId, 'from-host');
        assert.equal(value, 7);
        assert.equal(options.signal.aborted, false);
        assert.equal(options.context.marker, 42);
        const image = { type: 'image', mimeType: 'image/png',
          data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=' };
        const images = [image];
        if (scenario === 'autoYield') {
          images.push(image, {...image, data: Buffer.concat([Buffer.from(image.data, 'base64'), Buffer.from('inline')])});
        }
        return { type: 'libfx.tool-result', text: 'Host saw ' + value, images };
      } } }, toolContext: { marker: 42 },
  }),
  writeCheckpointImage: ['hostTools', 'store', 'storedRestore', 'storedJournal', 'autoYield', 'window', 'restoreWindow'].includes(scenario) ? (...args) => storeImage(...args) : undefined,
  [Symbol.for('libfx.imageWindow')]: scenario === 'window' ? { images: 1 } : undefined,
  resizeImage: scenario === 'resize' ? image => resize(image) : undefined,
  onEvent(event) {
    if (event.type === 'acp.receive') {
      if (event.message.method === 'libgx/journal_append') {
        const type = event.message.params.type;
        if ((scenario === 'hostTools' && type === 'turn_committed') ||
            (scenario === 'fencedProgress' && type === 'tool_intent')) releaseStore.resolve();
      }
      const calls = event.message.params?.update?._meta?.fx?.runningCalls;
      if (calls) runningCalls = calls;
    }
    if (event.type === 'output.backpressure') pressure?.resolve(event);
    if (event.type === 'acp.send') {
      sent.push(event.message.method);
      if (event.message.method === 'session/prompt') {
        if (scenario === 'store') imageFrame = event.message.params.prompt.filter(block => block.type === 'image');
        abortOnSend?.abort();
      }
    }
  },
  workspace, sessionId, checkpoint: scenario === 'restoreWindow' ? await readFile(join(workspace, 'window.fxcp')) : scenario === 'storedRestore' ? await readFile(join(workspace, 'named.fxcp')) : scenario === 'restore' ? await readFile(join(workspace, 'saved.fxcp')) : undefined, confirm: async ({ toolCall }) => {
    assert.equal(toolCall.title.includes(['pressure', 'rerun'].includes(scenario) ? 'write_file' : 'read_file'), true);
    approvals++;
    if (scenario === 'yield' && !sessionId) {
      const a = turn.yield();
      assert.equal(turn.yield(), a);
      await a;
      return true;
    }
    if (approvals === 1 && !sessionId && scenario === 'handoff') {
      const retained = turn.steer([{ type: 'text', text: 'Guidance to retain.' }], 'steer-1');
      const removed = turn.steer('Guidance to withdraw.');
      const before = sent.length;
      assert.throws(() => turn.steer('é'.repeat(32769)), /65536 bytes/);
      assert.throws(() => turn.steer('invalid ID', 'two words'), TypeError);
      assert.throws(() => turn.steer(''), TypeError);
      assert.equal(await turn.withdraw('unknown'), 'already_placed');
      assert.equal(sent.length, before);
      assert.equal(retained.id, 'steer-1');
      assert.deepEqual(await retained, { id: retained.id });
      assert.deepEqual(await removed, { id: removed.id });
      assert.equal(await turn.withdraw(removed.id), 'withdrawn');
    }
    return true;
  },
});
async function testOutputPressure() {
  pressure = Promise.withResolvers();
  const slow = engine.prompt('Stream all the chunks.');
  assert.equal((await pressure.promise).bufferedEvents, 256);
  let output = '';
  for await (const event of slow) if (event.type === 'text_delta') output += event.delta;
  assert.equal(output, 'chunk界'.repeat(400));
  assert.equal((await slow.result).stopReason, 'end_turn');
  pressure = Promise.withResolvers();
  const unread = engine.prompt('Wait to be cancelled.');
  await pressure.promise;
  unread.cancel();
  assert.equal((await unread.result).stopReason, 'cancelled');
  const reused = engine.prompt('Use the session again.');
  const events = [];
  for await (const event of reused) events.push(event);
  assert.deepEqual(events, [{ type: 'text_delta', delta: 'Reused.' }]);
  const write = engine.prompt('Write the file in full.');
  const starts = [];
  for await (const event of write) if (event.type === 'tool_start') starts.push(event);
  assert.equal(starts.length, 1);
  assert.equal(starts[0].inputTruncated, true);
  assert.equal('input' in starts[0], false);
  assert.ok(Buffer.byteLength(starts[0].inputPreview) <= 65536);
  assert.equal(await readFile(join(workspace, 'preview.txt'), 'utf8'), '界'.repeat(24000));
  const limited = await engine.prompt('Keep reaching the output limit.').result;
  assert.equal(limited.stopReason, 'max_output_tokens');
  assert.equal(limited.usage.outputTokens, 21);
}

async function testYield() {
  assert.throws(() => engine.prompt('invalid', {yieldAt: -1}), /yieldAt/);
  turn = sessionId ? engine.resume({ yieldAt: 1 }) : engine.prompt('Read note twice.', {turnId: 'yield-turn'});
  assert.equal(turn.id, 'yield-turn');
  assert.equal((await turn.result).stopReason, 'yielded');
  assert.equal(approvals, 1);
  if (sessionId) {
    turn = engine.resume({ yieldAt: 1 });
    assert.equal(turn.id, 'yield-turn');
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.equal(engine.resume(), null);
    assert.equal(approvals, 1);
  }
}

async function testConversation() {
  const before = sent.length;
  const aborted = engine.prompt('Already cancelled.', { signal: AbortSignal.abort() });
  assert.equal(sent.length, before);
  await assert.rejects(aborted.steer('late guidance'), /no prompt is running/);
  assert.equal((await aborted.result).stopReason, 'cancelled');
  const reader = aborted[Symbol.asyncIterator]();
  assert.throws(() => aborted[Symbol.asyncIterator](), /only one event consumer/);
  assert.equal((await reader.next()).done, true);
  abortOnSend = new AbortController();
  const observed = engine.prompt('Cancel from the send observer.', { signal: abortOnSend.signal });
  assert.equal((await observed.result).stopReason, 'cancelled');
  assert.deepEqual(sent.slice(before), ['session/prompt']);
  abortOnSend = undefined;
  async function retryCompleted() {
    const before = sent.length;
    const again = engine.prompt('Do not run this twice.', { turnId: 'review-1' });
    assert.equal(again.id, 'review-1');
    assert.deepEqual(await again.result, { stopReason: 'end_turn', usage: {} });
    for await (const event of again) assert.fail('duplicate turn emitted ' + event.type);
    assert.equal(sent.length, before);
  }
  if (sessionId && scenario === 'handoff') {
    await retryCompleted();
    turn = engine.prompt('Do not repeat interrupted work.', { turnId: 'transfer-1' });
  } else {
    turn = sessionId ? engine.resume() : engine.prompt('Read note.txt.', { turnId: 'review-1' });
  }
  assert.ok(turn);
  if (sessionId) assert.equal(turn.id, scenario === 'crash' ? null : 'transfer-1');
  const events = [];
  for await (const event of turn) events.push(event);
  const result = await turn.result;
  assert.equal(result.stopReason, 'end_turn');
  assert.equal(events.filter(e => e.type === 'text_delta').map(e => e.delta).join(''), scenario === 'crash' ? '' : 'Checked.');
  if (sessionId && scenario === 'handoff') {
    assert.deepEqual(events.filter(e => e.type === 'user_message'), [{ type: 'user_message', id: 'saved-steer', text: 'Guidance across handoff.' }]);
    await assert.rejects(engine.followUp([{ type: 'image' }]), /text blocks/);
    await assert.rejects(engine.followUp('é'.repeat(32769)).accepted, /65536 bytes/);
    const ids = JSON.parse(await readFile(join(workspace, 'follow-ups.json'), 'utf8'));
    const first = engine.followUp('live first');
    const second = engine.followUp([{ type: 'text', text: 'live second' }]);
    for (const entry of [first, second]) {
      assert.deepEqual(await entry.accepted, { id: entry.id });
      const turn = await entry;
      assert.equal(turn.id, entry.id);
      assert.equal((await turn.result).stopReason, 'end_turn');
    }
    for (const id of ids) {
      const before = sent.length;
      const skipped = engine.resume({ signal: AbortSignal.abort() });
      assert.equal(skipped.id, id);
      assert.equal((await skipped.result).stopReason, 'cancelled');
      assert.equal(sent.length, before);
      const queued = engine.resume();
      assert.equal(queued.id, id);
      assert.equal((await queued.result).stopReason, 'end_turn');
    }
  }
  assert.equal(engine.resume(), null);
  if (sessionId) assert.equal(approvals, 0);
  if (!sessionId) {
    await retryCompleted();
    assert.equal(approvals, 1);
    assert.deepEqual(events.filter(e => e.type === 'user_message'), [{ type: 'user_message', id: 'steer-1', text: 'Guidance to retain.' }]);
    assert.equal(await turn.withdraw('steer-1'), 'already_placed');
    assert.ok(events.some(e => e.type === 'tool_end' && e.content.includes('content from file')));
    const wait = engine.prompt('Read note.txt again and report.', { turnId: 'transfer-1' });
    assert.throws(() => engine.resume(), /active turn/);
    for await (const e of wait) {
      if (e.type === 'text_delta' && e.delta === 'Change course.') {
        await wait.steer('Redirect now.', 'redirect');
      }
      if (e.type === 'text_delta' && e.delta === 'Waiting.') {
        await wait.steer('Guidance across handoff.', 'saved-steer');
        const pending = ['stored first', 'stored second'].map(text => engine.followUp(text));
        const accepted = await Promise.all(pending.map(entry => entry.accepted));
        await writeFile(join(workspace, 'follow-ups.json'), JSON.stringify(accepted.map(item => item.id)));
        wait.cancel({ reason: 'handoff' });
        for (const entry of pending) await assert.rejects(entry, /handed off/);
        break;
      }
    }
    assert.equal((await wait.result).stopReason, 'cancelled');
    assert.throws(() => engine.resume(), /handed off/);
  }
}
try {
  if (scenario === 'cancelFollowUp') {
    const queued = engine.followUp('Cancel me immediately.');
    const started = await queued;
    started.cancel();
    assert.equal((await started.result).stopReason, 'cancelled');
    assert.equal(engine.resume(), null);
    await writeFile(join(workspace,'cancel-follow-up.json'),JSON.stringify({format:'libfx-journal-v1', events:journalEvents()}));
  } else if (scenario === 'reopenFollowUp') {
    assert.equal(engine.resume(), null, 'cancelled follow-up ran again');
  } else if (scenario === 'checkpoint' || scenario === 'restore') {
    const image = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=';
    const bytes = Buffer.concat([Buffer.alloc(7), Buffer.from(image, 'base64'), Buffer.alloc(3)]);
    const pixels = new DataView(bytes.buffer, bytes.byteOffset + 7, bytes.length - 10);
    const input = scenario === 'restore' ? 'Recall the image.' : [
      { type: 'text', text: 'Remember this image.' },
      { type: 'image', mimeType: 'image/png', data: pixels },
      { type: 'resource', uri: 'file:///notes.txt', text: 'Flat resource contents.' },
    ];
    const before = sent.length;
    for (const invalid of [
      '', [{ type: 'text', text: 4 }], [{ type: 'resource', uri: 'file:///empty' }],
      [{ type: 'image', mimeType: 'image/jpeg', data: pixels }],
      [{ type: 'image', mimeType: 'image/png', data: image.slice(0, -2) + 'J=' }],
      [{ type: 'image', mimeType: 'image/png', sourceRef: 'invalid\nref' }],
    ]) assert.throws(() => engine.prompt(invalid), TypeError);
    assert.throws(() => engine.prompt('é'.repeat(4 * 1024 * 1024)), RangeError);
    assert.equal(sent.length, before);
    turn = engine.prompt(input);
    await assert.rejects(engine.checkpoint(), /cannot checkpoint while a prompt is active/);
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.equal(approvals, scenario === 'restore' ? 0 : 1);
    const saved = await engine.checkpoint();
    assert.ok(saved instanceof Uint8Array);
    assert.equal(Buffer.from(saved.subarray(0, 4)).toString(), 'FXCP');
    if (scenario === 'checkpoint') await writeFile(join(workspace, 'saved.fxcp'), saved);
  } else if (scenario === 'window') {
    const names = [];
    storeImage = async (name, bytes) => {
      names.push(name);
      await writeFile(join(workspace, name), bytes);
    };
    const pixels = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=', 'base64');
    for (const tag of ['first', 'second']) {
      const image = Buffer.concat([pixels, Buffer.from(tag)]);
      const turn = engine.prompt([{ type: 'text', text: tag }, { type: 'image', data: image, mimeType: 'image/png' }]);
      assert.equal((await turn.result).stopReason, 'end_turn');
    }
    assert.equal((await engine.prompt('Which image remains?').result).stopReason, 'end_turn');
    await writeFile(join(workspace, 'window.fxcp'), await engine.checkpoint());
    await unlink(join(workspace, names[0]));
  } else if (scenario === 'restoreWindow') {
    assert.equal((await engine.prompt('Recall the retained image.').result).stopReason, 'end_turn');
  } else if (scenario === 'store') {
    const pixels = Buffer.alloc(2200000, 51);
    Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=', 'base64').copy(pixels);
    const digest = createHash('sha256').update(pixels).digest('hex');
    const image = { type: 'image', mimeType: 'image/png', data: pixels };
    const before = sent.length;
    storeImage = () => { throw new Error('store offline'); };
    await assert.rejects(engine.prompt([image]).result, /store offline/);
    const writing = Promise.withResolvers();
    storeImage = () => { writing.resolve(); return new Promise(() => {}); };
    const stop = engine.prompt([image]);
    await writing.promise;
    stop.cancel();
    assert.equal((await stop.result).stopReason, 'cancelled');
    assert.equal(sent.length, before);
    storeImage = async (name, bytes) => {
      assert.equal(name, digest);
      assert.deepEqual(Buffer.from(bytes), pixels);
      await writeFile(join(workspace, name), bytes);
      bytes.fill(0); // The image store owns its argument once the call begins.
    };
    const turn = engine.prompt([{ type: 'text', text: 'Remember both images.' }, image, image]);
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.deepEqual(imageFrame.map(image => image._meta.fx), [{stored:digest, attachment:1}, {stored:digest, attachment:2}]);
    assert.ok(imageFrame.every(image => image.data === undefined));
    const checkpoint = Buffer.from(await engine.checkpoint());
    assert.ok(checkpoint.length < 32768);
    assert.ok(checkpoint.includes(Buffer.from(digest)));
    await writeFile(join(workspace, 'named.fxcp'), checkpoint);
    const journal = {format:'libfx-journal-v1', events:journalEvents()};
    for (const event of journal.events) {
      assert.equal(event.v, event.data.execution.schema_version >= 11 ? 4 : 3);
      assert.deepEqual(event.data.user.images.map(image => image.inline_ref), [digest,digest]);
    }
    const record = JSON.stringify(journal);
    assert.ok(record.length < 32768);
    await writeFile(join(workspace, 'named-journal.json'), record);
  } else if (scenario === 'storedJournal') {
    assert.equal((await engine.prompt('Recall both journal images.').result).stopReason, 'end_turn');
  } else if (scenario === 'storedRestore') {
    const saved = await readFile(join(workspace, 'named.fxcp'));
    assert.deepEqual(Buffer.from(await engine.checkpoint()), saved);
    assert.equal((await engine.prompt('Recall both images.').result).stopReason, 'end_turn');
  } else if (scenario === 'resize') {
    const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=', 'base64');
    const gray = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAAAAAA6fptVAAAACklEQVR42mNkAAAAAgAB4iG8MwAAAABJRU5ErkJggg==', 'base64');
    const input = { type: 'image', data: 'AQID', mimeType: 'image/custom' };
    const before = sent.length;
    const entered = Promise.withResolvers();
    resize = () => { entered.resolve(); return new Promise(() => {}); };
    const interrupted = engine.prompt([input]);
    await entered.promise;
    interrupted.cancel();
    assert.equal((await interrupted.result).stopReason, 'cancelled');
    resize = () => ({ bytes: 'bad', mimeType: 'image/png' });
    await assert.rejects(engine.prompt([input]).result, /resizeImage must return/);
    resize = () => ({ bytes: new Uint8Array(4 * 1024 * 1024), mimeType: 'image/png' });
    await assert.rejects(engine.prompt([input]).result, RangeError);
    resize = () => ({ bytes: new Uint8Array(3 * 1024 * 1024), mimeType: 'image/png' });
    await assert.rejects(engine.prompt([input, input]).result, /frame limit/);
    assert.equal(sent.length, before);
    // Once resized pixels exceed the combined budget, keep referenced
    // originals by name and avoid reading later referenced Blobs.
    class Unread extends Blob { arrayBuffer() { throw new Error('unexpected image read'); } }
    const referenced = { ...input, sourceRef: 'host:large' };
    const oversized = Buffer.alloc(3200000);
    png.copy(oversized);
    let conversions = 0;
    resize = () => { conversions++; return { bytes: oversized, mimeType: 'image/png' }; };
    abortOnSend = new AbortController();
    const aggregate = engine.prompt([referenced, input, {
      type: 'image', sourceRef: 'host:unread', data: new Unread([png], { type: 'image/png' }),
    }], { signal: abortOnSend.signal });
    assert.equal((await aggregate.result).stopReason, 'cancelled');
    assert.equal(conversions, 2);
    abortOnSend = undefined;
    const source = new Uint8Array(5 * 1024 * 1024);
    source[0] = 7;
    const scratch = new Uint8Array(256);
    const seen = [];
    resize = async ({ bytes, mimeType }) => {
      seen.push([bytes.constructor.name, bytes.length, bytes[0], mimeType]);
      const output = seen.length === 1 ? png : gray;
      scratch.set(output);
      return { bytes: scratch.subarray(0, output.length), mimeType: 'image/png' };
    };
    const valid = engine.prompt([
      { type: 'image', data: source, mimeType: 'image/custom' },
      { type: 'image', data: new Blob([Uint8Array.of(8)], { type: 'image/jpeg' }) },
      { type: 'image', sourceRef: 'host:original', mimeType: 'image/png' },
    ]);
    source.fill(0);
    assert.equal((await valid.result).stopReason, 'end_turn');
    assert.deepEqual(seen, [['Uint8Array', source.length, 7, 'image/custom'], ['Uint8Array', 1, 8, 'image/jpeg']]);
  } else if (scenario === 'blob') {
    const pixels = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=', 'base64');
    class HeldImage extends Blob {
      read = Promise.withResolvers();
      arrayBuffer() { return this.read.promise; }
    }
    const image = () => new HeldImage([pixels], { type: 'image/png' });
    const prompt = data => engine.prompt([{ type: 'image', data }]);
    const before = sent.length;
    const held = image();
    const cancelled = prompt(held);
    const steer = cancelled.steer('Pending steer.');
    const yielding = cancelled.yield();
    cancelled.cancel();
    assert.equal((await cancelled.result).stopReason, 'cancelled');
    await assert.rejects(steer, /no prompt is running/);
    await yielding;
    const unreadable = image();
    const failed = prompt(unreadable);
    const pendingFailure = failed.steer('Steer before failed read.');
    unreadable.read.reject(new Error('image read failed'));
    await Promise.all([assert.rejects(failed.result, /image read failed/), assert.rejects(pendingFailure, /image read failed/)]);

    assert.equal(sent.length, before);
    const valid = image();
    const turn = prompt(valid);
    const withdrawn = turn.steer('withdraw this', 'early');
    assert.equal(await turn.withdraw('early'), 'withdrawn');
    valid.read.resolve(Uint8Array.from(pixels).buffer);
    assert.deepEqual(await withdrawn, { id: 'early', withdrawn: true });
    assert.equal((await turn.result).stopReason, 'end_turn');
  } else if (scenario === 'rerun') {
    assert.throws(() => engine.resume({ onAmbiguous: 'rerun' }), /onAmbiguous must be a function/);
    const before = sent.length;
    assert.throws(() => engine.resume({ onAmbiguous() { throw new Error('decision unavailable'); } }), /decision unavailable/);
    const abort = new AbortController();
    const cancelled = engine.resume({ signal: abort.signal, onAmbiguous() { abort.abort(); return 'rerun'; } });
    assert.equal((await cancelled.result).stopReason, 'cancelled');
    assert.equal(sent.length, before);
    const asked = [];
    const turn = engine.prompt('Retry the saved turn.', { turnId: 'unfinished', onAmbiguous(call) {
      asked.push(call);
      return 'rerun';
    } });
    const events = [];
    for await (const event of turn) events.push(event);
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.deepEqual(asked, [{ executionId: 'in-flight', name: 'write_file', input: { path: 'unconfirmed.txt', content: 'unexpected' } }]);
    const activity = events.filter(e => e.id === 'in-flight');
    assert.deepEqual(activity.map(e => e.type), ['tool_start', 'tool_end']);
    assert.equal(activity[1].isError, false);
    assert.equal(approvals, 1);
    assert.equal(await readFile(join(workspace, 'unconfirmed.txt'), 'utf8'), 'unexpected');
  } else if (scenario === 'ambiguous') {
    assert.deepEqual(runningCalls, [{ id: 'in-flight', name: 'write_file', arguments: '{"path":"unconfirmed.txt","content":"unexpected"}' }]);
    const resumed = engine.resume();
    const events = [];
    for await (const event of resumed) events.push(event);
    assert.equal((await resumed.result).stopReason, 'end_turn');
    const [answer, ...other] = events.filter(event => event.id === 'in-flight');
    assert.equal(answer.type, 'tool_end');
    assert.equal(answer.name, 'write_file');
    assert.equal(answer.isError, true);
    assert.match(answer.content, /may have partly run/);
    assert.equal(other.length, 0);
    assert.equal(approvals, 0);
    await assert.rejects(readFile(join(workspace, 'unconfirmed.txt')), { code: 'ENOENT' });
  } else if (['journalAccepted', 'journalPlaced', 'journalFollowUp'].includes(scenario)) {
    const turn = engine.resume();
    if (scenario === 'journalFollowUp') assert.match(turn.id, /^in_/);
    else assert.equal(turn.id, 'queued-turn');
    for await (const _ of turn) {}
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.equal(engine.resume(), null);
  } else if (scenario.startsWith('journal')) {
    assert.equal((await engine.prompt('duplicate', { turnId: 'closed-one' }).result).stopReason, 'end_turn');
    const ambiguous = [];
    const resumed = engine.resume({ onAmbiguous(call) { ambiguous.push(call); } });
    assert.deepEqual(ambiguous, scenario === 'journalIntent' ? [{executionId: 'saved-lookup', name: 'lookup', input: {}}] : []);
    assert.equal(resumed.id, 'open-two');
    let text = '';
    for await (const event of resumed) if (event.type === 'text_delta') text += event.delta;
    assert.equal((await resumed.result).stopReason, 'end_turn');
    assert.equal(text, 'Resumed on gx.');
    assert.equal(engine.resume(), null);
  } else if (['fencedWrite','fencedFile','fencedProgress'].includes(scenario)) {
    const turn = engine.prompt('Reject this tool before it executes.');
    const fenced = error => error.code === 'FX_JOURNAL_APPEND_FAILED' && error.cause instanceof FxFencedError;
    await Promise.all([assert.rejects(turn.result, fenced), assert.rejects(async () => { for await (const _ of turn) {} }, fenced)]);
    const before = sent.length;
    const queued = engine.followUp("Do not queue after losing the lease.");
    await Promise.all([assert.rejects(queued, fenced), assert.rejects(queued.accepted, fenced)]);
    assert.equal(sent.length, before);
    assert.deepEqual(hostTrace, []);
    assert.equal(approvals, 0);
    await assert.rejects(readFile(join(workspace, 'fenced.txt')), {code:'ENOENT'});
    assert.deepEqual(journalEvents().map(e => e.type), scenario === 'fencedProgress' ? ['turn_progress'] : ['turn_progress', 'turn_progress']);
  } else if (['resumeWrites','resumeDelta'].includes(scenario)) {
    const resumed = engine.resume({onAmbiguous() { assert.fail('all tool results were recorded'); }});
    assert.equal(resumed.id,'host-write');
    for await (const _ of resumed) {}
    assert.equal((await resumed.result).stopReason,'end_turn');
    assert.deepEqual(hostTrace,[]);
    assert.equal(journalEvents().filter(e=>e.type==='turn_resumed').length,1);
    assert.equal(journalEvents().at(-1).type,'turn_committed');
  } else if (scenario === 'reopenWrites') {
    assert.equal((await engine.prompt('duplicate', {turnId:'host-write'}).result).stopReason, 'end_turn');
    assert.equal(engine.resume(), null);
  } else if (scenario === 'autoYield') {
    const attempted = [];
    storeImage = (digest, bytes) => {
      attempted.push(digest);
      if (Buffer.from(bytes).subarray(-6).toString() === 'inline') throw new Error('store is full');
      return writeFile(join(workspace, digest), bytes);
    };
    turn = engine.prompt('Pause after the saved tools.', {turnId:'save-yield'});
    for await (const _ of turn) {}
    assert.equal((await turn.result).stopReason, 'yielded');
    await engine.close();
    assert.equal(memory.checkpoint.through, memory.records.at(-1).cursor);
    const result = journalEvents().find(event => event.type === 'tool_result' && event.data.images?.length);
    assert.equal(result.v, 3);
    assert.equal(typeof result.data.images[0].inline_ref,'string');
    const [first, duplicate, inline] = result.data.images;
    assert.equal(first.data, undefined);
    assert.equal(duplicate.inline_ref, first.inline_ref);
    assert.equal(duplicate.data, undefined);
    assert.equal(inline.inline_ref, undefined);
    assert.equal(Buffer.from(inline.data, 'base64').subarray(-6).toString(), 'inline');
    assert.deepEqual(attempted, [first.inline_ref, createHash('sha256').update(Buffer.from(inline.data, 'base64')).digest('hex')]);
    await writeFile(join(workspace,'yielded.fxsn'), memory.checkpoint.data);
  } else if (scenario === 'restoreAutoYield') {
    const resumed = engine.resume({onAmbiguous() {assert.fail('completed tool reported as running');}});
    assert.equal(resumed.id,'save-yield');
    for await (const _ of resumed) {}
    assert.equal((await resumed.result).stopReason,'end_turn');
    assert.deepEqual(hostTrace,[]);
  } else if (scenario === 'compactHistory') {
    for (const prompt of ['first', 'second', 'third', '/compact']) {
      assert.equal((await engine.prompt(prompt).result).stopReason, 'end_turn');
    }
    const events = journalEvents();
    assert.equal(events.at(-1).type, 'history_replaced');
    assert.equal(events.at(-1).data[0].kind, 'compacted_summary');
    assert.equal(events.filter(e => e.type === 'turn_committed').length, 3);
    await writeFile(join(workspace,'compacted-journal.json'), JSON.stringify({format:'libfx-journal-v1',events}));
  } else if (scenario === 'reopenHistory') {
    assert.equal(engine.resume(), null);
    assert.equal((await engine.prompt('continue').result).stopReason, 'end_turn');
  } else if (scenario === 'hostTools') {
    let refused = 0;
    storeImage = () => { refused++; throw new Error('image store is full'); };
    const turn = engine.prompt('Call the host function.', {turnId:'host-write'});
    const events = [];
    for await (const event of turn) events.push(event);
    assert.equal((await turn.result).stopReason, 'end_turn');
    assert.deepEqual(hostTrace, [1, 0, 'write-end', 3]);
    const tool = events.filter(event => event.id === 'from-host');
    assert.deepEqual(tool.map(event => event.type), ['tool_start', 'tool_end']);
    assert.equal(tool[1].content, 'Host saw 7');
    const records = journalEvents();
    assert.deepEqual(batches[0], {types:['turn_progress'], barrier:true});
    assert.ok(batches.some(batch => !batch.barrier && batch.types.includes('tool_result')));
    assert.ok(batches.some(batch => batch.barrier && batch.types.includes('tool_intent')));
    assert.ok(batches.at(-1).types.includes('turn_committed') && batches.at(-1).types.length > 1);
    assert.equal(batches.at(-1).barrier, true);
    assert.equal(refused, 1);
    const shot = records.find(e => e.type === 'tool_result' && e.data.id === 'from-host');
    assert.ok(shot.data.images[0].data.startsWith('iVBOR'));
    assert.equal(shot.data.images[0].inline_ref, undefined);
    assert.equal(records[0].turnId, 'host-write');
    assert.equal(records.at(-1).type, 'turn_committed');
    assert.equal(records.filter(e => e.type === 'tool_result').length, 5);
    await engine.close();
    assert.equal(memory.checkpoint.through, memory.records.at(-1).cursor);
    assert.equal(memory.checkpoint.data[4], 1);
    await writeFile(join(workspace,'completed.fxsn'),memory.checkpoint.data);
    await writeFile(join(workspace,'gx-journal.json'), JSON.stringify({format:'libfx-journal-v1',events:records}));
    assert.equal(approvals, 0);
  } else if (scenario === 'pressure') await testOutputPressure();
  else if (scenario === 'yield') await testYield();
  else await testConversation();
  console.log(engine.sessionId);
} finally {
  await engine.close();
}
