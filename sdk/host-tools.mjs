import { preparePromptImages, promptBlocks } from './prompt-input.mjs';

export function hostTools(value) {
  if (value !== undefined && (!value || typeof value !== 'object')) throw new TypeError('tools must be an array or an object');
  const descriptors = [], executors = new Map(), names = new Set();
  const keyed = !Array.isArray(value);
  for (const [key, tool] of Object.entries(value ?? {})) {
    if (!tool || typeof tool !== 'object') throw new TypeError(`tool ${key} must be an object`);
    const name = keyed ? key : tool.name;
    if (keyed && tool.name !== undefined && tool.name !== key) throw new TypeError(`tool ${key} has a different name: ${tool.name}`);
    if (typeof name !== 'string' || !/^[A-Za-z0-9_-]{1,64}$/.test(name)) throw new TypeError(`tool ${key} has an invalid name`);
    if (names.has(name)) throw new TypeError(`duplicate tool name: ${name}`);
    names.add(name);
    for (const field of ['providerExecuted', 'writes', 'idempotent']) {
      if (tool[field] !== undefined && typeof tool[field] !== 'boolean') throw new TypeError(`tool ${name} ${field} must be a boolean`);
    }
    if (tool.providerExecuted) {
      if (tool.execute !== undefined) throw new TypeError(`provider-executed tool ${name} must not define execute()`);
      descriptors.push({ name, providerExecuted: true });
      continue;
    }
    const { description, execute, writes, idempotent } = tool;
    if (typeof description !== 'string') throw new TypeError(`tool ${name} requires a description`);
    if (typeof execute !== 'function') throw new TypeError(`tool ${name} requires execute()`);
    const inputSchema = JSON.parse(JSON.stringify(tool.inputSchema) ?? 'null');
    if (!inputSchema || typeof inputSchema !== 'object' || Array.isArray(inputSchema)) throw new TypeError(`tool ${name} requires an object inputSchema`);
    if (Buffer.byteLength(description) > 65536 || Buffer.byteLength(JSON.stringify(inputSchema)) > 65536) throw new RangeError(`tool ${name} description or schema exceeds 64 KiB`);
    descriptors.push({ name, description, inputSchema, ...(writes !== undefined && { writes }), ...(idempotent && { idempotent }) });
    executors.set(name, execute);
  }
  const sorted = [...descriptors].sort((a, b) => a.name < b.name ? -1 : 1);
  let digest = 0x811c9dc5;
  for (const byte of Buffer.from(JSON.stringify(sorted))) digest = Math.imul(digest ^ byte, 0x01000193);
  return { descriptors, executors, hash: (digest >>> 0).toString(16).padStart(8, '0') };
}

export async function hostResult(value, signal, writeImage) {
  if (value?.type !== 'libfx.tool-result') return { text: typeof value === 'string' ? value : JSON.stringify(value) ?? 'null' };
  if (typeof value.text !== 'string' || !Array.isArray(value.images) || value.images.some(image => image?.type !== 'image')) throw new TypeError('invalid typed tool result');
  const images = value.images.length ? await preparePromptImages(promptBlocks(value.images), signal, undefined, writeImage, {toolResult: true}) : [];
  return { text: value.text, images, isError: value.isError === true };
}
