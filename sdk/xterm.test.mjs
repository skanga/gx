import assert from 'node:assert/strict';
import test from 'node:test';
import { encodeXtermKeyEvent, xtermAdapter } from './node.mjs';

function key(key, modifiers = {}) {
  return { type: 'keydown', key, ...modifiers };
}

test('modified xterm keystrokes match the gx terminal protocol', () => {
  assert.equal(encodeXtermKeyEvent(key('Enter', { shiftKey: true })), '\x1b[13;2u');
  for (const [name, seq] of Object.entries({
    ArrowLeft: '1;9D', ArrowRight: '1;9C', ArrowUp: '1;9A', ArrowDown: '1;9B',
    Backspace: '127;9u', c: '99;9u', a: '97;9u', x: '120;9u', z: '122;9u',
  })) {
    assert.equal(encodeXtermKeyEvent(key(name, { metaKey: true })), '\x1b[' + seq);
  }
  assert.equal(encodeXtermKeyEvent(key('Z', { metaKey: true, shiftKey: true })), '\x1b[122;10u');
  for (const event of [key('Enter'), key('c', { ctrlKey: true }), key('ArrowUp', { altKey: true }),
    key('constructor', { metaKey: true }), key('z', { type: 'keyup', metaKey: true })]) {
    assert.equal(encodeXtermKeyEvent(event), null);
  }
});

test('adapter forwards stream data and size changes and disposes listeners', () => {
  const writes = [], inputs = [], sizes = [];
  const term = {
    cols: 80, rows: 24, write(data) { writes.push(data); },
    onData(cb) { this.data = cb; return { dispose: () => delete this.data }; },
    onResize(cb) { this.resize = cb; return { dispose: () => delete this.resize }; },
  };
  const adapter = xtermAdapter(term);
  const bytes = new TextEncoder().encode('λ');
  adapter.write(bytes.subarray(0, 1));
  adapter.write(bytes.subarray(1));
  adapter.write('!');
  assert.equal(writes.join(''), 'λ!');
  const stopInput = adapter.onData(data => inputs.push(data));
  const stopResize = adapter.onResize(size => sizes.push(size));
  term.data('hello');
  term.cols = 42;
  term.resize({ cols: 42, rows: 24 });
  assert.equal(adapter.cols, 42);
  assert.equal(adapter.rows, 24);
  assert.deepEqual(inputs, ['hello']);
  assert.deepEqual(sizes, [{ cols: 42, rows: 24 }]);
  stopInput();
  stopResize();
  assert.equal(term.data, undefined);
  assert.equal(term.resize, undefined);
});

test('pointer and shortcut input honor selections, mouse mode, and unsubscription', () => {
  const element = new EventTarget();
  element.getBoundingClientRect = () => ({ left: 10, top: 50, right: 110, bottom: 100, width: 100, height: 50 });
  const term = { element, cols: 10, rows: 5, modes: { mouseTrackingMode: 'none' },
    attachCustomKeyEventHandler(cb) { this.key = cb; }, hasSelection() { return this.selected; } };
  const sent = [];
  const stop = xtermAdapter(term).onKeyData(data => sent.push(data));
  const fire = (type, data) => element.dispatchEvent(Object.assign(new Event(type, { cancelable: true }), data));
  const click = (end = {}) => {
    const pointer = { pointerId: 9, button: 0, clientX: 28, clientY: 67 };
    fire('pointerdown', pointer);
    fire('pointerup', { ...pointer, ...end });
  };
  click();
  click({ shiftKey: true });
  click({ clientX: 78 });
  click({ pointerId: 7 });
  term.modes.mouseTrackingMode = 'vt200';
  click();
  term.selected = true;
  assert.equal(term.key(key('c', { metaKey: true })), true);
  term.selected = false;
  assert.equal(term.key(key('c', { metaKey: true })), false);
  assert.equal(fire('keydown', { key: 'Enter', shiftKey: true }), false);
  stop();
  assert.equal(term.key(key('c', { metaKey: true })), true);
  term.modes.mouseTrackingMode = 'none';
  click();
  assert.equal(fire('keydown', { key: 'Enter', shiftKey: true }), true);
  assert.deepEqual(sent, ['\x1b[<0;2;2M\x1b[<0;2;2m', '\x1b[99;9u', '\x1b[13;2u']);
});
