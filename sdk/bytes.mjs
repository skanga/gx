const encoder = new TextEncoder();
export const utf8 = text => encoder.encode(text);
export const byteLength = text => globalThis.Buffer?.byteLength(text) ?? utf8(text).length;

export function base64(bytes) {
  if (bytes.toBase64) return bytes.toBase64();
  if (globalThis.Buffer) return Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength).toString('base64');
  let binary = '';
  for (let start = 0; start < bytes.length; start += 8192) binary += String.fromCharCode(...bytes.subarray(start, start + 8192));
  return btoa(binary);
}

export function fromBase64(text) {
  if (Uint8Array.fromBase64) return Uint8Array.fromBase64(text);
  if (globalThis.Buffer) return new Uint8Array(Buffer.from(text, 'base64'));
  return Uint8Array.from(atob(text), char => char.charCodeAt(0));
}

export const hex = bytes => Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('');
