import { connectEngine } from './node-engine.mjs';
import { closeSync } from 'node:fs';
import { createRequire } from 'node:module';
import { Duplex } from 'node:stream';
import { createInterface } from 'node:readline';
import { Socket } from 'node:net';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

export { createMemoryPersistence, FxFencedError, FxJournalVersionError } from './journal.mjs';
export { memory, wakeHandler } from './durable.mjs';
export { encodeXtermKeyEvent, xtermAdapter } from './xterm.mjs';
export { listModels } from './models.mjs';

const require = createRequire(import.meta.url);
const defaultAddon = fileURLToPath(new URL('../dist/libgx.node', import.meta.url));

/** Open an in-process, duplex ACP transport. End the stream to release the session. */
export function openCore({ nativeAddon = defaultAddon, workspace, stateDir, readCheckpointImage, ...options }) {
  if (!workspace || !stateDir) throw new TypeError('workspace and stateDir are required');
  const addon = require(resolve(nativeAddon));
  if (readCheckpointImage !== undefined && typeof readCheckpointImage !== 'function') {
    throw new TypeError('readCheckpointImage must be a function');
  }
  const fds = addon.openCore(JSON.stringify({
    ...options, workspace: resolve(workspace), stateDir: resolve(stateDir),
    checkpointImageReader: readCheckpointImage !== undefined,
  }));
  const sockets = [];
  try {
    for (const [i, fd] of fds.entries()) {
      sockets.push(new Socket({ fd, readable: i % 2 === 0, writable: i % 2 !== 0 }));
    }
    const [readable, writable, imageQueries, imageReplies] = sockets;
    writable.once('finish', () => writable.destroy());
    const stream = Duplex.from({ readable, writable });
    if (readCheckpointImage) {
      if (!imageQueries || !imageReplies) throw new Error('native addon does not support checkpoint image reads');
      const stopImages = () => { imageQueries.destroy(); imageReplies.destroy(); };
      stream.once('close', stopImages);
      writable.once('finish', stopImages);
      imageReplies.on('error', error => stream.destroy(error));
      serveImageReads(imageQueries, imageReplies, readCheckpointImage).catch(error => stream.destroy(error));
    }
    return stream;
  } catch (error) {
    for (const socket of sockets) socket.destroy();
    for (const fd of fds.slice(sockets.length)) closeSync(fd);
    throw error;
  }
}

// The Go decoder issues one digest at a time. Send raw bytes on a separate
// pipe so even a large prompt image fits without an ACP JSON frame.
async function serveImageReads(input, output, readImage) {
  for await (const digest of createInterface({ input })) {
    if (!/^[0-9a-f]{64}$/.test(digest)) throw new Error('invalid checkpoint image digest');
    let bytes;
    try {
      const value = await readImage(digest);
      if (ArrayBuffer.isView(value)) bytes = new Uint8Array(value.buffer, value.byteOffset, value.byteLength);
      else if (value instanceof ArrayBuffer) bytes = new Uint8Array(value);
      else if (value != null) throw new TypeError('expected checkpoint image bytes');
      if (bytes?.byteLength > 20 * 1024 * 1024) throw new RangeError('checkpoint image is too large');
    } catch (error) {
      if (output.destroyed) return;
      const message = Buffer.from(String(error?.message ?? error).slice(0, 1024) || 'checkpoint image read failed');
      const header = Buffer.alloc(4);
      // Negative lengths carry error text, zero denotes a missing image.
      header.writeInt32LE(-message.length);
      output.write(Buffer.concat([header, message]));
      continue;
    }
    if (output.destroyed) return;
    const header = Buffer.alloc(4);
    // Zero means absent. An empty byte array is present but cannot match
    // an image digest. Negative error lengths occupy -1 through -4096.
    header.writeInt32LE(bytes?.byteLength === 0 ? -4097 : bytes?.byteLength ?? 0);
    output.write(header);
    if (bytes?.byteLength) output.write(bytes);
  }
}

function normalizeInstructions(value = '') {
  if (Array.isArray(value) && value.every(entry => typeof entry === 'string')) {
    value = value.filter(Boolean).join('\n\n');
  }
  if (typeof value !== 'string') throw new TypeError('instructions must be a string or an array of strings');
  if (Buffer.byteLength(value) > 64 * 1024) throw new RangeError('instructions exceed the 65536 byte limit');
  return value;
}

/** Start or reopen a local gx session and stream its prompt events. */
export async function createGxEngine(options) {
  const { checkpoint, journalSnapshot, journalRecords, persistence, checkpointAfterBytes, resizeImage, writeCheckpointImage, instructions, tools, toolContext, ...coreOptions } = options;
  const imageStore = persistence?.[Symbol.for('libfx.persistenceImages')];
  if (imageStore != null && (typeof imageStore.get !== 'function' || typeof imageStore.put !== 'function')) {
    throw new TypeError('the persistence image store requires get and put');
  }
  let readFailure;
  if (coreOptions.readCheckpointImage === undefined && imageStore != null) {
    coreOptions.readCheckpointImage = async digest => {
      try {
        const value = await imageStore.get(digest);
        if (value != null && !(value instanceof ArrayBuffer) && !ArrayBuffer.isView(value)) {
          throw new TypeError('an image the image store returns must be bytes');
        }
        return value;
      } catch (error) {
        readFailure = { error };
        throw error;
      }
    };
  }
  const writeImage = writeCheckpointImage === undefined && imageStore != null
    ? (digest, bytes) => imageStore.put(digest, bytes) : writeCheckpointImage;
  if (instructions !== undefined || coreOptions.systemPrompt === undefined) {
    coreOptions.hostInstructions = normalizeInstructions(instructions);
  }
  try {
    return await connectEngine(openCore(coreOptions), { ...coreOptions, checkpoint, journalSnapshot, journalRecords, persistence, checkpointAfterBytes, resizeImage, writeCheckpointImage: writeImage, tools, toolContext });
  } catch (error) {
    if (readFailure) throw readFailure.error;
    throw error;
  }
}
