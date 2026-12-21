import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import { createMemoryPersistence, FxFencedError, FxJournalVersionError } from './node.mjs';
import { encodeRestoreRecords, openJournal } from './journal.mjs';

test('retries return the original cursor and concurrent writers are fenced', async () => {
  const store = createMemoryPersistence();
  const input = Buffer.from([1, 2, 3]).subarray(1);
  const append = (key, expected) => store.append({ expected, idempotencyKey: key, data: input, barrier: true });
  const [writer, contender] = await Promise.allSettled([append('first', null), append('other', null)]);
  assert.deepEqual(writer, { status: 'fulfilled', value: { cursor: '1' } });
  assert.equal(contender.status, 'rejected');
  assert.ok(contender.reason instanceof FxFencedError);
  assert.equal(contender.reason.code, 'FX_FENCED');
  await append('second', '1');
  assert.deepEqual(await append('first', null), { cursor: '1' });
  await store.saveCheckpoint({ through: '1', data: input });
  input.fill(0);
  const loaded = await store.load();
  assert.deepEqual(loaded.journal.map(r => r.cursor), ['2']);
  assert.deepEqual([...loaded.journal[0].data], [2, 3]);
  assert.deepEqual([...loaded.checkpoint.data], [2, 3]);
  loaded.checkpoint.data.fill(4);
  loaded.journal[0].data.fill(5);
  assert.deepEqual([...store.checkpoint.data], [2, 3]);
  assert.deepEqual([...store.records[1].data], [2, 3]);
});

const record = events => Buffer.from(JSON.stringify({ format: 'libfx-journal-v1', events }));
const fixture = name => readFile(new URL('../internal/session/testdata/' + name, import.meta.url));

test('a paginated store can return a record spanning the snapshot boundary', async () => {
  const events = JSON.parse(await fixture('journal-lookup.json'));
  const snapshot = await fixture('journal-closed-one.fxsn');
  async function* pages() {
    yield { cursor: 'first', data: record(events.slice(0, 6)) };
    yield { cursor: 'second', data: record(events.slice(6)) };
  }
  const [encoded] = await encodeRestoreRecords(pages(), snapshot);
  const tail = JSON.parse(Buffer.from(encoded, 'base64')).events;
  assert.deepEqual(tail.map(event => event.seq), [5, 6, 7, 8, 9, 10]);
  assert.equal(tail[3].data, null);
  assert.deepEqual(tail[4], events[8]);
  await assert.rejects(encodeRestoreRecords([{ cursor: '', data: record([]) }]), /cursor/);
  await assert.rejects(encodeRestoreRecords([Buffer.from('{"format":"libfx-journal-v6"}')]), FxJournalVersionError);
});

test('loading a paginated store captures its checkpoint before consuming the tail', async () => {
  const snapshot = await fixture('journal-closed-one.fxsn');
  const backing = Buffer.from(snapshot);
  async function* journal() {
    backing.fill(0);
    yield { cursor: 'tail', data: record([]) };
  }
  const store = { ...createMemoryPersistence(), load: async () => ({
    checkpoint: { through: 'prefix', data: backing }, journal: journal(),
  }) };
  const loaded = await openJournal(store);
  assert.deepEqual(Buffer.from(loaded.snapshot), snapshot);
  let readTail = false;
  store.load = async () => ({ checkpoint: {through: 'prefix', data: Buffer.alloc(4 * 1024 * 1024 + 1)},
    journal: (async function* () { readTail = true; })() });
  await assert.rejects(openJournal(store), {code: 'FX_JOURNAL_TOO_LARGE'});
  assert.equal(readTail, false);
});

test('superseded progress does not count against the restore budget', async () => {
  const progress = { v: 1, type: 'turn_progress', turn: 1, seq: 1, data: { text: 'x'.repeat(4 * 1024 * 1024) } };
  const replacement = { ...progress, seq: 2, data: { text: 'current' } };
  const [encoded] = await encodeRestoreRecords([record([progress]), record([replacement])]);
  assert.deepEqual(JSON.parse(Buffer.from(encoded, 'base64')).events, [{ ...progress, data: null }, replacement]);
  await assert.rejects(encodeRestoreRecords([record([progress])]), { code: 'FX_JOURNAL_TOO_LARGE' });
});

test('checkpoint saves preserve the suffix and retry failed writes', async () => {
  const store = createMemoryPersistence();
  const entered = Promise.withResolvers();
  const release = Promise.withResolvers();
  let attempts = 0;
  const journal = await openJournal({ ...store, async saveCheckpoint(input) {
    if (++attempts === 1) throw new Error('unavailable');
    if (attempts === 2) { entered.resolve(); await release.promise; }
    await store.saveCheckpoint(input);
  }});
  const capture = async pos => Uint8Array.of(pos.journalSeq);
  await journal.append('turn_committed', {}, {}, 'first');
  await journal.checkpoint(1024, capture);
  assert.equal(attempts, 0);
  await assert.rejects(journal.checkpoint(0, capture), /unavailable/);
  assert.equal(store.checkpoint, null);
  const slow = journal.checkpoint(0, capture);
  await entered.promise;
  await journal.append('turn_committed', {}, {}, 'second');
  release.resolve();
  assert.deepEqual(await slow, {through:'1', bytes:1});
  assert.deepEqual((await store.load()).journal.map(row => row.cursor), ['2']);
  assert.deepEqual(await journal.checkpoint(0, capture), {through:'2', bytes:1});
  assert.deepEqual([...store.checkpoint.data], [2]);
  await journal.checkpoint(0, capture);
  assert.equal(attempts, 3);
});

test('compaction replaces history and open progress at one durable cursor', async () => {
  const store = createMemoryPersistence();
  const journal = await openJournal(store);
  const progress = {execution:{tool_steps:[]}, tool_state:'none'};
  await journal.append('turn_progress', progress, {turnId:'active'});
  await journal.append('tool_result', {id:'finished'});
  await journal.append('compacted_progress', {history:[], progress});
  assert.equal(store.records.length, 3);
  const {events} = JSON.parse(Buffer.from(store.records[2].data));
  assert.deepEqual(events.map(e => [e.type, e.seq, e.turn]), [
    ['history_replaced', 3, 1], ['turn_progress', 4, 1],
  ]);
  const [encoded] = await encodeRestoreRecords(store.records);
  const result = JSON.parse(Buffer.from(encoded,'base64')).events[1];
  assert.equal(result.data, null);
  assert.equal(result.answeredId, 'finished');
  await journal.append('turn_committed', {});
  assert.equal(JSON.parse(Buffer.from(store.records[3].data)).events[0].seq, 5);
});

test('journal versions match the execution and image fields each event carries', async () => {
  const store = createMemoryPersistence();
  const journal = await openJournal(store);
  const plain = {user:{images:[]}, execution:{schema_version:10, tool_steps:[]}, tool_state:'none'};
  const dropped = {...plain, user:{images:[{dropped:true}]}};
  const toolImage = {...plain, execution:{schema_version:10, tool_steps:[{tool_results:[{tool_images:[{inline_ref:'saved'}]}]}]}};
  const notes = {...dropped, execution:{schema_version:11, tool_steps:[], context_notes:[{text:'note'}]}};
  await journal.append('turn_progress', plain);
  await journal.append('turn_progress', dropped);
  await journal.append('turn_committed', toolImage);
  await journal.append('compacted_progress', {history:[plain, toolImage, notes], progress:dropped});
  await journal.append('tool_result', {images:[{data:'bytes'}]});
  await journal.append('tool_result', {images:[{dropped:true}]});
  await journal.append('turn_resumed', {crashes:1});
  const versions = store.records.flatMap(row => JSON.parse(Buffer.from(row.data)).events.map(event => event.v));
  assert.deepEqual(versions, [1, 3, 3, 4, 3, 2, 3, 5]);
});

test('progress extends the last stored execution only while its prefix matches', async () => {
  const store = createMemoryPersistence();
  const marks = [];
  const journal = await openJournal({...store, [Symbol.for('libfx.journalMarks')]:true, append(input) {
    marks.push(input.marks);
    return store.append(input);
  }});
  const user = {text:'task', images:[{inline_ref:'stored'}]};
  const step = (text, time) => ({tool_results:[{output:text, created_at_ms:time}]});
  const progress = (steps, files = [], steering = []) => ({
    user, execution:{schema_version:10, tool_steps:steps, files, steering}, tool_state:'none', route_model:'fixture',
  });
  const save = data => journal.append('turn_progress', data);
  await save(progress([step('old', 1)]));
  await journal.append('tool_intent', [{id:'next'}]);
  await save(progress([step('old', 2), step('new', 3)], ['file'], ['guidance']));
  await save(progress([step('changed', 2), step('new', 3)], ['file'], ['guidance']));
  await save(progress([step('changed', 2), step('new', 3)], [], ['guidance']));
  await journal.append('turn_yielded');
  const entered = Promise.withResolvers(), release = Promise.withResolvers();
  const checkpoint = journal.checkpoint(0, async () => { entered.resolve(); await release.promise; return Uint8Array.of(0); });
  await entered.promise;
  await save(progress([step('changed', 2), step('new', 3)], [], ['guidance']));
  release.resolve();
  await checkpoint;
  const events = store.records.flatMap(row => JSON.parse(Buffer.from(row.data)).events);
  const delta = events[2];
  assert.deepEqual(marks[2], [{step:'2:none'}]);
  assert.deepEqual([delta.v, delta.base, delta.steps, delta.model], [2, 1, 2, 'fixture']);
  assert.equal(delta.data.user, undefined);
  assert.deepEqual(delta.data.execution, {schema_version:10, tool_steps:[step('new', 3)], files:['file'], steering:['guidance']});
  for (const i of [0, 3, 4, 6]) {
    assert.equal(events[i].base, undefined);
    assert.deepEqual(events[i].data.user, user);
  }
});

test('queued records split at the byte limit and retain ordered cursors and barriers', async () => {
  const store = createMemoryPersistence();
  const writes = [];
  const journal = await openJournal({...store, append(input) {
    writes.push(input);
    return store.append(input);
  }});
  const data = {id:'first', output:'x'.repeat(2300000)};
  await Promise.all([
    journal.append('tool_result', data, {}, undefined, false),
    journal.append('tool_result', {...data, id:'second'}, {}, undefined, false),
    journal.append('turn_yielded'),
  ]);
  assert.deepEqual(writes.map(w => [w.expected,w.barrier]), [[null,false],['1',true]]);
  assert.deepEqual(writes.map(w => JSON.parse(w.data).events.map(e => e.seq)), [[1],[2,3]]);
  assert.ok(writes[0].idempotencyKey.endsWith(':1') && writes[1].idempotencyKey.endsWith(':2'));
});

test('closing a resumed turn returns only unplaced steers before its terminal mark', async () => {
  for (const end of ['turn_committed', 'turn_progress_cleared']) {
    const store = createMemoryPersistence();
    const progress = {user:{text:'task'}, execution:{schema_version:10, tool_steps:[]}, tool_state:'none'};
    const first = await openJournal(store);
    await first.append('turn_progress', progress, {turnId:'original'});
    for (const id of ['placed', 'removed', 'held', 'later']) {
      await first.append('input_accepted', {id, text:id, kind:id === 'later' ? 'follow_up' : 'steer'});
    }
    await first.append('turn_progress', progress, {inputs:['placed']});
    await first.append('input_withdrawn', {id:'removed'});
    await first.append('turn_yielded');
    const batches = [];
    const resumed = await openJournal({...store, marks:true, append(input) {
      batches.push(input);
      return store.append(input);
    }});
    await resumed.append('turn_resumed', {crashes:0});
    await resumed.append('input_accepted', {id:'new', text:'new', kind:'steer'});
    await resumed.append(end, end === 'turn_committed' ? progress : undefined);
    const last = batches.at(-1);
    assert.deepEqual(last.marks, [{withdrawn:'held'}, {withdrawn:'new'}, {end:true}]);
    const {events} = JSON.parse(Buffer.from(last.data));
    assert.deepEqual(events.map(e => [e.seq, e.type, e.data?.id]), [
      [11, 'input_withdrawn', 'held'], [12, 'input_withdrawn', 'new'], [13, end, undefined],
    ]);
  }
});
