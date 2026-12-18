import { byteLength } from './bytes.mjs';

// Flatten the public SDK model choice for the native provider configuration.
export function modelChoice(options) {
  let { model, effort, fast, ultrafast } = options;
  if (model !== null && typeof model === 'object' && !Array.isArray(model)) {
    if (['effort', 'fast', 'ultrafast'].some(key => Object.hasOwn(options, key))) {
      throw new TypeError('model options cannot be mixed with top-level effort, fast, or ultrafast');
    }
    for (const key of Object.keys(model)) {
      if (!['id', 'effort', 'fast', 'ultrafast'].includes(key)) throw new TypeError('unsupported model option: ' + key);
    }
    if (model.id === undefined) throw new TypeError('model.id is required');
    ({ id: model, effort, fast, ultrafast } = model);
  }
  if (model !== undefined) {
    if (typeof model !== 'string' || !model.length) throw new TypeError('model must be a non-empty string');
    if (byteLength(model) > 1024) throw new RangeError('model exceeds the 1024 byte limit');
  }
  if (effort !== undefined) {
    if (typeof effort !== 'string' || !effort.length) throw new TypeError('effort must be a non-empty string');
    if (byteLength(effort) > 64) throw new RangeError('effort exceeds the 64 byte limit');
    if (/[^A-Za-z0-9._-]/.test(effort)) throw new TypeError('effort must contain only letters, digits, periods, underscores or hyphens');
  }
  for (const [name, value] of Object.entries({ fast, ultrafast })) {
    if (value !== undefined && typeof value !== 'boolean') throw new TypeError(name + ' must be a boolean');
  }
  return { model, effort, fast, ultrafast };
}

export function normalizeInstructions(value = '') {
  if (Array.isArray(value) && value.every(entry => typeof entry === 'string')) {
    value = value.filter(Boolean).join('\n\n');
  }
  if (typeof value !== 'string') throw new TypeError('instructions must be a string or an array of strings');
  if (byteLength(value) > 64 * 1024) throw new RangeError('instructions exceed the 65536 byte limit');
  return value;
}
