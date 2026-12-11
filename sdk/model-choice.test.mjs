import assert from 'node:assert/strict';
import test from 'node:test';
import { gxHarness } from './gx-harness.mjs';
import { durableEngine } from './node-engine.mjs';
import { modelChoice } from './model-choice.mjs';

test('model choices enforce fx byte limits, option names and boolean types', () => {
  assert.equal(modelChoice({model: 'é'.repeat(512)}).model.length, 512);
  for (const model of ['é'.repeat(513), {}, null, [], {id: 'm', effort: 'a'.repeat(65)},
    {id: 'm', fast: 0}, {id: 'm', ultrafast: 'yes'}, {id: 'm', effort: 'a b'}, {id: 'm', other: true}]) {
    assert.throws(() => modelChoice({model}));
  }
  assert.throws(() => modelChoice({model: {id: 'm'}, effort: undefined}), /mixed/);
});

test('durable session overrides replace the entire model choice and preserve independent instructions', async () => {
  const opened = [];
  const harness = gxHarness(async options => {
    opened.push(options);
    return { [durableEngine]: {} };
  }, String)({ model: {id: 'base', effort: 'high', ultrafast: true}, instructions: 'base instructions' });
  for (const settings of [{model: {id: 'session', fast: false}}, {instructions: 'custom'}]) {
    await harness.open({settings: JSON.parse(JSON.stringify(harness.settings(settings)))});
  }
  assert.deepEqual(modelChoice(opened[0]), {model: 'session', effort: undefined, fast: false, ultrafast: undefined});
  assert.equal(opened[0].instructions, 'base instructions');
  assert.deepEqual(modelChoice(opened[1]), {model: 'base', effort: 'high', fast: undefined, ultrafast: true});
  assert.equal(opened[1].instructions, 'custom');
  assert.throws(() => harness.settings({model: {id: 'x', fast: 1}}));
});
