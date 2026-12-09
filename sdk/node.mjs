import { connectEngine } from './node-engine.mjs';
import { closeSync } from 'node:fs';
import { createRequire } from 'node:module';
import { Duplex } from 'node:stream';
import { Socket } from 'node:net';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const require = createRequire(import.meta.url);
const defaultAddon = fileURLToPath(new URL('../dist/libgx.node', import.meta.url));

/** Open an in-process, duplex ACP transport. End the stream to release the session. */
export function openCore({ nativeAddon = defaultAddon, workspace, stateDir, ...options }) {
  if (!workspace || !stateDir) throw new TypeError('workspace and stateDir are required');
  const addon = require(resolve(nativeAddon));
  const [readFD, writeFD] = addon.openCore(JSON.stringify({
    ...options, workspace: resolve(workspace), stateDir: resolve(stateDir),
  }));
  let readable, writable;
  try {
    readable = new Socket({ fd: readFD, readable: true, writable: false });
    writable = new Socket({ fd: writeFD, readable: false, writable: true });
    writable.once('finish', () => writable.destroy());
    return Duplex.from({ readable, writable });
  } catch (error) {
    if (readable) readable.destroy(); else closeSync(readFD);
    if (writable) writable.destroy(); else closeSync(writeFD);
    throw error;
  }
}

/** Start or reopen a local gx session and stream its prompt events. */
export async function createGxEngine(options) {
  const { checkpoint, ...coreOptions } = options;
  return connectEngine(openCore(coreOptions), { ...coreOptions, checkpoint });
}
