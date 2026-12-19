import { byteLength, utf8 } from './bytes.mjs';
import { preparePromptImages, promptBlocks } from './prompt-input.mjs';

export function hostTools(value) {
  if (value !== undefined && (!value || typeof value !== 'object')) throw new TypeError('tools must be an array or an object');
  const descriptors = [], executors = new Map(), names = new Set();
  const keyed = !Array.isArray(value);
  const entries = keyed ? Object.entries(value ?? {}) : value.entries();
  for (const [key, tool] of entries) {
    if (!tool || typeof tool !== 'object') throw new TypeError(`tool ${key} must be an object`);
    const name = keyed ? key : tool.name;
    if (keyed && tool.name !== undefined && tool.name !== key) throw new TypeError(`tool ${key} has a different name: ${tool.name}`);
    if (typeof name !== 'string' || !/^[A-Za-z0-9_-]{1,64}$/.test(name)) throw new TypeError(`tool ${key} has an invalid name`);
    if (names.has(name)) throw new TypeError(`duplicate tool name: ${name}`);
    names.add(name);
    if (tool.providerExecuted !== undefined && typeof tool.providerExecuted !== 'boolean') {
      throw new TypeError(`tool ${name} providerExecuted must be a boolean`);
    }
    if (tool.providerExecuted) {
      if (tool.execute !== undefined) throw new TypeError(`provider-executed tool ${name} must not define execute()`);
      descriptors.push({ name, providerExecuted: true });
      continue;
    }
    const { description, execute, writes, idempotent } = tool;
    if (typeof description !== 'string') throw new TypeError(`tool ${name} requires a description`);
    if (typeof execute !== 'function') throw new TypeError(`tool ${name} requires execute()`);
    for (const field of ['writes', 'idempotent']) {
      if (tool[field] !== undefined && typeof tool[field] !== 'boolean') throw new TypeError(`tool ${name} ${field} must be a boolean`);
    }
    let inputSchema;
    try {
      inputSchema = JSON.parse(JSON.stringify(tool.inputSchema) ?? 'null');
    } catch {
      throw new TypeError(`tool ${name} inputSchema must be JSON-serializable`);
    }
    if (!inputSchema || typeof inputSchema !== 'object' || Array.isArray(inputSchema)) throw new TypeError(`tool ${name} requires an object inputSchema`);
    if (byteLength(description) > 65536 || byteLength(JSON.stringify(inputSchema)) > 65536) throw new RangeError(`tool ${name} description or schema exceeds 64 KiB`);
    descriptors.push({ name, description, inputSchema, ...(writes !== undefined && { writes }), ...(idempotent && { idempotent }) });
    executors.set(name, execute);
  }
  const sorted = [...descriptors].sort((a, b) => a.name < b.name ? -1 : 1);
  let digest = 0x811c9dc5;
  for (const byte of utf8(JSON.stringify(sorted))) digest = Math.imul(digest ^ byte, 0x01000193);
  return { descriptors, executors, hash: (digest >>> 0).toString(16).padStart(8, '0') };
}

const resultLimit = 8 * 1024 * 1024;
const imageDataLimit = 5 * 1024 * 1024;

function omitReferencedPixels(images) {
  return images.map(image => image.sourceRef !== undefined
    ? {type: 'image', mimeType: image.mimeType, sourceRef: image.sourceRef} : image);
}

function boundedRichImages(text, images) {
  if (byteLength(JSON.stringify({text, images})) <= resultLimit) return images;
  const reduced = omitReferencedPixels(images);
  if (byteLength(JSON.stringify({text, images: reduced})) > resultLimit) {
    throw new RangeError('typed tool result exceeds the result limit');
  }
  return reduced;
}

export async function hostResult(value, signal, writeImage) {
  if (value?.type !== 'libfx.tool-result') return { text: typeof value === 'string' ? value : JSON.stringify(value) ?? 'null' };
  if (typeof value.text !== 'string' || !Array.isArray(value.images) || value.images.length > 8) throw new TypeError('invalid typed tool result');
  let images = value.images.map(image => {
    if (image?.type !== 'image' || (image.data === undefined && image.sourceRef === undefined)) throw new TypeError('invalid tool image');
    if (typeof image.data === 'string' && image.data.length > imageDataLimit) {
      if (image.sourceRef === undefined) throw new TypeError('invalid tool image');
      return {type:'image', mimeType:image.mimeType, sourceRef:image.sourceRef};
    }
    return image;
  });
  if (images.length) images = promptBlocks(images, false, true);
  // Check the complete content before storing pixels. Store metadata or loaded
  // Blob bytes can change its size, so check again after preparing them.
  images = boundedRichImages(value.text, images);
  if (images.some(image => image.data !== undefined && (writeImage || typeof image.data !== 'string'))) {
    images = await preparePromptImages(images, signal, undefined, writeImage, {toolResult: true});
    if (!images) return null;
    images = boundedRichImages(value.text, images);
  }
  return {text: value.text, images, isError: value.isError === true};
}

export function hostReply(id, result) {
  function reply(images) {
    return images
      ? { content: JSON.stringify({text: result.text, images}), contentType: 'rich', isError: !!result.isError }
      : { content: result.text, isError: !!result.isError };
  }
  const fits = value => byteLength(JSON.stringify({jsonrpc: '2.0', id, result: value})) + 1 <= resultLimit;
  const full = reply(result.images);
  if (fits(full)) return full;
  if (result.images?.some(image => image.data !== undefined && image.sourceRef !== undefined)) {
    const reduced = reply(omitReferencedPixels(result.images));
    if (fits(reduced)) return reduced;
  }
  return {content: 'Host tool result exceeded the response frame limit', isError: true};
}
