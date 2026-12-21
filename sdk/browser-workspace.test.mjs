import assert from 'node:assert/strict';
import test from 'node:test';
import {createWorkspaceFS} from './browser.mjs';

test('workspace snapshots copy caller bytes and keep separate file positions', async () => {
  const source = Uint8Array.of(1, 2, 3);
  const fs = createWorkspaceFS({'/repo/a': source, '/repo/empty': null});
  const call = (method, ...args) => new Promise((resolve, reject) =>
    fs[method](...args, (err, value) => err ? reject(err) : resolve(value)));
  source.fill(0);
  assert.deepEqual(await call('readdir', '/repo'), ['a', 'empty']);
  assert.deepEqual(await call('readdir', '/repo/empty'), []);
  const fd = await call('open', '/repo/a', 0, 0);
  const other = await call('open', '/repo/a', 0, 0);
  const buffer = new Uint8Array(2);
  assert.equal(await call('read', fd, buffer, 0, 2, null), 2);
  assert.deepEqual([...buffer], [1, 2]);
  assert.equal(await call('read', fd, buffer, 0, 2, null), 1);
  assert.equal(buffer[0], 3);
  assert.equal(await call('read', other, buffer, 0, 1, null), 1);
  assert.equal(buffer[0], 1);
  await call('close', fd);
  await assert.rejects(call('fstat', fd), {code:'EBADF'});
  await assert.rejects(call('open', '/repo/a', fs.constants.O_RDWR, 0), {code:'EROFS'});
  await assert.rejects(call('stat', '/outside'), {code:'ENOENT'});
  await call('close', other);
});

test('workspace snapshots require unambiguous file and directory names', () => {
  for (const files of [{'relative': ''}, {'/a/../b': ''}, {'/a': '', '/a/b': ''}, {'/a/b': '', '/a': ''}]) {
    assert.throws(() => createWorkspaceFS(files), TypeError);
  }
});

test('writable files preserve open handles across replacement and snapshot copies', async () => {
  const fs = createWorkspaceFS({'/work/old': 'before', '/work/tmp': 'after'}, {writable:true});
  const call = (method, ...args) => new Promise((resolve, reject) =>
    fs[method](...args, (err, value) => err ? reject(err) : resolve(value)));
  const old = await call('open', '/work/old', 0, 0);
  const linked = await call('open', '/work/tmp', fs.constants.O_RDWR, 0);
  await call('link', '/work/tmp', '/work/same');
  const reader = await call('open', '/work/same', 0, 0);
  assert.equal(fs.gxTryLock(linked, false), true);
  assert.equal(fs.gxTryLock(reader, true), false);
  await call('rename', '/work/tmp', '/work/old');
  await call('write', linked, Uint8Array.of(33), 0, 1, 5);
  await call('close', linked);
  assert.equal(fs.gxTryLock(reader, true), true);
  const bytes = new Uint8Array(6);
  await call('read', old, bytes, 0, 6, null);
  assert.equal(new TextDecoder().decode(bytes), 'before');
  await call('close', reader);
  await call('close', old);
  const snapshot = fs.snapshot();
  assert.equal(new TextDecoder().decode(snapshot['/work/same']), 'after!');
  snapshot['/work/old'].fill(0);
  assert.equal(new TextDecoder().decode(fs.snapshot()['/work/old']), 'after!');
  await assert.rejects(call('rename', '/work', '/work/sub'), {code:'EINVAL'});
  await call('rename', '/work', '/moved');
  assert.deepEqual(await call('readdir', '/moved'), ['same', 'old']);
  await assert.rejects(call('rmdir', '/moved'), {code:'ENOTEMPTY'});
});
