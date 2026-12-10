// Account for base64 expansion and the reserved ACP envelope before encoding pixels.
const frameLimit = 8 * 1024 * 1024;
const imageLimit = 5 * 1024 * 1024 * 3 / 4;
const blobSize = Object.getOwnPropertyDescriptor(Blob.prototype, 'size').get;
const signatures = {
  'image/png': ['89504e470d0a1a0a'],
  'image/jpeg': ['ffd8ff'],
  'image/gif': ['474946383761', '474946383961'],
  'image/webp': ['52494646'],
};

function imageSize(data) {
  if (typeof data === 'string') {
    if (!data.length || data.length % 4 || !/^[A-Za-z0-9+/]*={0,2}$/.test(data) || /[\r\n]/.test(data)) {
      throw new TypeError('expected canonical base64 image data');
    }
    const tail = data.slice(-4);
    if (Buffer.from(tail, 'base64').toString('base64') !== tail) throw new TypeError('expected canonical base64 image data');
    return data.length / 4 * 3 - (data.endsWith('==') ? 2 : Number(data.endsWith('=')));
  }
  if (data instanceof ArrayBuffer || ArrayBuffer.isView(data)) return data.byteLength;
  throw new TypeError('expected image bytes or base64');
}

function imageBlock({ data, mimeType, sourceRef }, index) {
  if (data instanceof Blob) {
    if (mimeType !== undefined && mimeType !== data.type) throw new TypeError('image mimeType disagrees with Blob.type');
    mimeType = data.type;
  }
  if (typeof mimeType !== 'string' || !Object.hasOwn(signatures, mimeType)) throw new TypeError(`unsupported MIME type for image block ${index}`);
  if (sourceRef !== undefined) {
    if (typeof sourceRef !== 'string' || !sourceRef.length || /[\x00-\x1f\x7f\uD800-\uDFFF]/u.test(sourceRef)) {
      throw new TypeError('invalid image sourceRef');
    }
    if (Buffer.byteLength(sourceRef) > 512) throw new RangeError('image sourceRef exceeds 512 bytes');
  }
  const block = { type: 'image', mimeType, ...(sourceRef !== undefined && { sourceRef }) };
  if (data === undefined && sourceRef !== undefined) return { block, size: 0 };
  const size = data instanceof Blob ? blobSize.call(data) : imageSize(data);
  if (!size) throw new TypeError('expected non-empty image data');
  if (size > imageLimit) {
    if (sourceRef !== undefined) return { block, size: 0 };
    throw new RangeError(`image block ${index} exceeds ${imageLimit} bytes`);
  }
  return { block, size, data };
}

export function promptBlocks(input) {
  const blocks = typeof input === 'string' ? [{ type: 'text', text: input }] : input;
  if (!Array.isArray(blocks)) throw new TypeError('expected prompt text or content blocks');
  const images = [];
  const prompt = blocks.map((value, index) => {
    switch (value?.type) {
      case 'text':
        if (typeof value.text !== 'string') throw new TypeError(`text block ${index} requires text`);
        return { type: 'text', text: value.text };
      case 'resource': {
        const { uri, text } = value.resource ?? value;
        if (typeof uri !== 'string' || (text !== undefined && typeof text !== 'string')) throw new TypeError(`invalid resource block ${index}`);
        return { type: 'resource', resource: { uri, ...(text !== undefined && { text }) } };
      }
      case 'image': {
        if (images.length === 8) throw new RangeError('prompt cannot contain more than 8 images');
        const image = imageBlock(value, index);
        images.push(image);
        return image.block;
      }
      default: throw new TypeError(`unsupported prompt block at index ${index}`);
    }
  });
  if (!images.length && !prompt.some(b => b.type === 'text' && b.text.length)) throw new TypeError('prompt is empty');
  const frameBase = Buffer.byteLength(JSON.stringify({ sessionId: '', prompt })) + 128;
  const attachmentOverhead = Buffer.byteLength(',"_meta":{"fx":{"attachment":4294967295}}');
  const frameSize = () => images.reduce((sum, img) => sum + (img.size ? attachmentOverhead + 4 * Math.ceil(img.size / 3) : 0), frameBase);
  if (frameSize() > frameLimit) {
    for (const image of images) {
      if (image.block.sourceRef !== undefined) image.size = 0;
    }
    if (frameSize() > frameLimit) throw new RangeError(`prompt exceeds the ${frameLimit} byte frame limit`);
  }
  for (const { block, data, size } of images) {
    if (!size) continue;
    if (data instanceof Blob) {
      block.data = data;
      continue;
    }
    const bytes = typeof data === 'string' ? Buffer.from(data.slice(0, 16), 'base64') :
      ArrayBuffer.isView(data) ? Buffer.from(data.buffer, data.byteOffset, data.byteLength) : Buffer.from(data);
    const header = bytes.subarray(0, 12).toString('hex');
    if (!signatures[block.mimeType].some(sig => header.startsWith(sig)) ||
        (block.mimeType === 'image/webp' && header.slice(16) !== '57454250')) {
      throw new TypeError(`image bytes do not match ${block.mimeType}`);
    }
    block.data = typeof data === 'string' ? data : bytes.toString('base64');
  }
  return prompt;
}

// A cancelled turn releases its caller even if a host Blob's read never settles.
export async function readBlobPrompt(blocks, signal) {
  let stop;
  const stopped = new Promise(resolve => { stop = () => resolve(null); });
  signal.addEventListener('abort', stop, { once: true });
  try {
    const prepared = [];
    for (const block of blocks) {
      if (signal.aborted) return null;
      if (!(block.data instanceof Blob)) {
        prepared.push(block);
        continue;
      }
      const data = await Promise.race([block.data.arrayBuffer(), stopped]);
      if (signal.aborted) return null;
      if (!(data instanceof ArrayBuffer)) throw new TypeError('invalid Blob image bytes');
      prepared.push({ ...block, data });
    }
    return promptBlocks(prepared);
  } finally {
    signal.removeEventListener('abort', stop);
  }
}
