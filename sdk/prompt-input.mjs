import { base64, fromBase64, byteLength, hex } from './bytes.mjs';

// Account for base64 expansion and the reserved ACP envelope before encoding pixels.
const frameLimit = 8 * 1024 * 1024;
const imageLimit = 5 * 1024 * 1024 * 3 / 4;
const totalImageLimit = frameLimit * 3 / 4;
const blobSize = typeof Blob === 'undefined' ? undefined : Object.getOwnPropertyDescriptor(Blob.prototype, 'size').get;
function blobLength(data) {
  if (!blobSize || !data || typeof data !== 'object' || ArrayBuffer.isView(data) || data instanceof ArrayBuffer) return null;
  try { return blobSize.call(data); } catch { return null; }
}
const signatures = {
  'image/png': ['89504e470d0a1a0a'],
  'image/jpeg': ['ffd8ff'],
  'image/gif': ['474946383761', '474946383961'],
  'image/webp': ['52494646'],
};

function base64Size(data, index) {
  if (data.length % 4 || !/^[A-Za-z0-9+/]*={0,2}$/.test(data) || /[\r\n]/.test(data)) {
    throw new TypeError(`image prompt block ${index} requires canonical base64 data`);
  }
  const tail = data.slice(-4);
  if (base64(fromBase64(tail)) !== tail) throw new TypeError(`image prompt block ${index} requires canonical base64 data`);
  return data.length / 4 * 3 - (data.endsWith('==') ? 2 : Number(data.endsWith('=')));
}

function imageBlock({ data, mimeType, sourceRef }, index, resize) {
  if (sourceRef !== undefined) {
    if (typeof sourceRef !== 'string' || !sourceRef.length) {
      throw new TypeError(`image prompt block ${index} sourceRef must be a non-empty string`);
    }
    if (byteLength(sourceRef) > 512) throw new RangeError(`image prompt block ${index} sourceRef exceeds the 512 byte libfx limit`);
    if (/[\x00-\x1f\x7f\uD800-\uDFFF]/u.test(sourceRef)) {
      throw new TypeError(`image prompt block ${index} sourceRef must be valid UTF-8 without ASCII controls`);
    }
  }
  const blobBytes = blobLength(data);
  if (blobBytes !== null) {
    if (mimeType !== undefined && mimeType !== data.type) throw new TypeError(`image prompt block ${index} mimeType disagrees with Blob.type`);
    mimeType = data.type;
  }
  const referenceOnly = data === undefined && sourceRef !== undefined;
  const source = blobBytes !== null ? 'blob' : typeof data === 'string' && data.length ? 'base64' : 'bytes';
  const bytes = source === 'bytes' ? byteView(data) : undefined;
  if (!referenceOnly && source === 'bytes' && !bytes?.length) {
    throw new TypeError(`image prompt block ${index} requires base64 data, bytes, or a Blob`);
  }
  if (typeof mimeType !== 'string' || !mimeType.length || mimeType.length > 128) {
    throw new TypeError(`image prompt block ${index} requires a mimeType`);
  }
  const block = { type: 'image', mimeType, ...(sourceRef !== undefined && { sourceRef }) };
  if (referenceOnly) return { block, index, size: 0 };
  const size = blobBytes ?? bytes?.byteLength ?? base64Size(data, index);
  if (!size) throw new TypeError(`image prompt block ${index} requires a non-empty Blob with a valid size`);
  if (!resize && size > imageLimit) {
    if (sourceRef !== undefined) return { block, index, size: 0 };
    throw new RangeError(`image prompt block ${index} exceeds the ${imageLimit} byte per-image libfx limit`);
  }
  return { block, size, data:bytes ?? data, source, index };
}

function normalizePrompt(input, resize, toolResult) {
  const blocks = typeof input === 'string' ? [{ type: 'text', text: input }] : input;
  if (!Array.isArray(blocks)) throw new TypeError('prompt input must be a string or an array of prompt blocks');
  const images = [];
  const prompt = blocks.map((value, index) => {
    if (!value || typeof value !== 'object') throw new TypeError(`prompt block ${index} must be an object`);
    switch (value.type) {
      case 'text':
        if (typeof value.text !== 'string') throw new TypeError(`text prompt block ${index} requires text`);
        return { type: 'text', text: value.text };
      case 'resource': {
        const { uri, text } = value.resource || value;
        if (typeof uri !== 'string') throw new TypeError(`resource prompt block ${index} requires uri`);
        if (text !== undefined && typeof text !== 'string') throw new TypeError(`resource prompt block ${index} text must be a string`);
        return { type: 'resource', resource: { uri, ...(text !== undefined && { text }) } };
      }
      case 'image': {
        if (images.length === 8) throw new RangeError('prompt cannot contain more than 8 images');
        const image = imageBlock(value, index, resize);
        images.push(image);
        return image.block;
      }
      default: throw new TypeError(`unsupported prompt block type: ${String(value.type)}`);
    }
  });
  if (!images.length && !prompt.some(b => b.type === 'text' && b.text.length)) throw new TypeError('prompt is empty');
  const frameBase = toolResult ? 0 : byteLength(JSON.stringify({ sessionId: '', prompt })) + 128;
  const attachmentOverhead = byteLength(',"_meta":{"fx":{"attachment":4294967295}}');
  function frameSize() {
    let total = frameBase;
    for (const image of images) {
      if (!image.size) continue;
      if (!toolResult) total += attachmentOverhead;
      if (!resize) total += 4 * Math.ceil(image.size / 3);
    }
    return total;
  }
  function omitReferencedPixels() {
    for (const image of images) {
      if (image.block.sourceRef !== undefined) image.size = 0;
    }
  }
  const totalBytes = () => images.reduce((total, image) => total + image.size, 0);
  if (!resize && !toolResult && totalBytes() > totalImageLimit) {
    omitReferencedPixels();
    if (totalBytes() > totalImageLimit) throw new RangeError(`prompt images exceed the ${totalImageLimit} byte libfx limit`);
  }
  if (frameSize() > frameLimit) {
    if (!resize) omitReferencedPixels();
    if (frameSize() > frameLimit) throw new RangeError(toolResult ? 'tool images exceed the result limit' : `prompt exceeds the ${frameLimit} byte libfx frame limit`);
  }
  for (const { block, data, size, index, source } of images) {
    if ((!resize || !size) && !Object.hasOwn(signatures, block.mimeType)) {
      throw new TypeError(`image prompt block ${index} mimeType must be image/png, image/jpeg, image/gif or image/webp`);
    }
    if (!size) continue;
    if (!resize && source !== 'blob') {
      const bytes = source === 'base64' ? fromBase64(data.slice(0, 16)) : data;
      const header = hex(bytes.subarray(0, 12));
      const actual = Object.keys(signatures).find(type => signatures[type].some(sig => header.startsWith(sig)) &&
        (type !== 'image/webp' || header.slice(16) === '57454250'));
      if (!actual) throw new TypeError(`image prompt block ${index} is not a PNG, JPEG, GIF or WebP image`);
      if (actual !== block.mimeType) throw new TypeError(`image prompt block ${index} holds ${actual} data, not ${block.mimeType}`);
    }
    Object.assign(block, {source, byteLength:size, data});
  }
  return prompt;
}

// Validate synchronously, without reading Blobs, encoding pixel buffers or invoking a resize hook.
export function checkPromptInput(input, {resizeImage} = {}) {
  return normalizePrompt(input, resizeImage !== undefined, false);
}

export function promptBlocks(input, resize = false, toolResult = false, binary = false) {
  return normalizePrompt(input, resize, toolResult).map(block => {
    if (!block.source) return block;
    const {source, byteLength, data, ...image} = block;
    if (source === 'bytes') image.data = resize || binary ? Uint8Array.from(data) : base64(data);
    else image.data = binary && source === 'base64' ? fromBase64(data) : data;
    return image;
  });
}

function byteView(value) {
  if (ArrayBuffer.isView(value)) return new Uint8Array(value.buffer, value.byteOffset, value.byteLength);
  if (value instanceof ArrayBuffer) return new Uint8Array(value);
}

export async function preparePromptImages(blocks, signal, resizeImage, writeCheckpointImage, { toolResult = false, binary = false } = {}) {
  let stop;
  const stopped = new Promise(resolve => { stop = () => resolve(null); });
  signal.addEventListener('abort', stop, { once: true });
  try {
    const prepared = [];
    let imageBytes = 0, omitReferences = false;
    for (const [index, block] of blocks.entries()) {
      if (signal.aborted) return null;
      if (block.type !== 'image' || block.data === undefined) {
        prepared.push(block);
        continue;
      }
      const { data, ...image } = block;
      prepared.push(image);
      if (omitReferences && image.sourceRef !== undefined) continue;

      let bytes;
      if (blobLength(data) !== null) {
        const buffer = await Promise.race([data.arrayBuffer(), stopped]);
        if (signal.aborted) return null;
        // A Blob from another window returns that window's ArrayBuffer.
        bytes = byteView(ArrayBuffer.isView(buffer) ? buffer : new DataView(buffer));
      } else {
        bytes = typeof data === 'string' ? fromBase64(data) : byteView(data);
      }
      if (resizeImage) {
        const output = await Promise.race([resizeImage({ bytes, mimeType: image.mimeType }), stopped]);
        if (signal.aborted) return null;
        bytes = byteView(output?.bytes);
        if (!bytes?.length || typeof output.mimeType !== 'string' || !output.mimeType.length || output.mimeType.length > 128) {
          throw new TypeError(`resizeImage must return non-empty bytes and a mimeType for image prompt block ${index}`);
        }
        image.mimeType = output.mimeType;
      }
      if (bytes.length > imageLimit) {
        if (image.sourceRef !== undefined) continue;
        throw new RangeError(`image prompt block ${index} exceeds the ${imageLimit} byte per-image libfx limit`);
      }
      // The hook may reuse its output buffer when preparing the next image.
      image.data = resizeImage ? Uint8Array.from(bytes) : bytes;
      imageBytes += bytes.length;
      if (imageBytes > totalImageLimit) {
        omitReferences = true;
        for (const item of prepared) {
          if (item.sourceRef !== undefined && item.data !== undefined) {
            imageBytes -= item.data.byteLength;
            delete item.data;
          }
        }
        if (imageBytes > totalImageLimit) throw new RangeError(`prompt images exceed the ${totalImageLimit} byte libfx limit`);
      }
    }
    const prompt = promptBlocks(prepared, false, toolResult, binary);
    if (writeCheckpointImage) {
      // A tool has already run. Keep its pixels inline if the store refuses
      // them, and name every occurrence of pixels it did accept.
      const storedToolImages = toolResult ? new Map() : null;
      for (const block of prompt) {
        if (block.type !== 'image' || block.data === undefined) continue;
        if (signal.aborted) return null;
        if (storedToolImages?.has(block.data)) continue;
        const bytes = binary ? block.data : fromBase64(block.data);
        const digest = hex(new Uint8Array(await crypto.subtle.digest('SHA-256', bytes)));
        try {
          await Promise.race([writeCheckpointImage(digest, binary ? bytes.slice() : bytes), stopped]);
        } catch (error) {
          if (!toolResult) throw error;
          continue;
        }
        if (signal.aborted) return null;
        if (storedToolImages) storedToolImages.set(block.data, digest);
        else block._meta = { fx: { stored: digest } };
      }
      if (storedToolImages?.size) {
        for (const block of prompt) {
          const digest = storedToolImages.get(block.data);
          if (digest) block._meta = { fx: { stored: digest } };
        }
      }
    }
    return prompt;
  } finally {
    signal.removeEventListener('abort', stop);
  }
}
