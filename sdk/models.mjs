// Adapted from vercel-labs/fx. See notices/fx-LICENSE.
import { boundedText } from './response-text.mjs';

const encoder = new TextEncoder();
const catalogURL = 'https://ai-gateway.vercel.sh/coding-agent/v1/models';
const catalogBytes = 4 * 1024 * 1024;

export async function listModels(options = {}) {
  if (!options || typeof options !== 'object' || Array.isArray(options)) throw new TypeError('listModels() options must be an object');
  const { apiKey } = options;
  if (typeof apiKey !== 'string' || !apiKey.length) throw new TypeError('apiKey must be a non-empty string');
  if (encoder.encode(apiKey).length > 65536) throw new RangeError('apiKey exceeds 65536 bytes');
  const fetchModels = options.fetch ?? globalThis.fetch?.bind(globalThis);
  if (typeof fetchModels !== 'function') throw new TypeError('fetch is unavailable');
  const response = await fetchModels(catalogURL, { method: 'GET', headers: { authorization: 'Bearer ' + apiKey } });
  const tooLarge = () => new RangeError(`model catalog exceeds ${catalogBytes} bytes`);
  if (!response.ok || Number(response.headers.get('content-length')) > catalogBytes) {
    await response.body?.cancel().catch(() => {});
    if (!response.ok) throw new Error(`model catalog request failed with HTTP ${response.status}`);
    throw tooLarge();
  }
  let catalog;
  try {
    const decoder = new TextDecoder('utf-8', { fatal: true });
    let text;
    if (response.body) {
      text = await boundedText(response, catalogBytes, decoder);
      if (text === null) throw tooLarge();
    } else {
      const bytes = await response.arrayBuffer();
      if (bytes.byteLength > catalogBytes) throw tooLarge();
      text = decoder.decode(bytes);
    }
    catalog = JSON.parse(text);
  } catch (error) {
    if (error instanceof RangeError) throw error;
    throw new TypeError('model catalog response is malformed');
  }
  if (!Array.isArray(catalog?.data)) throw new TypeError('model catalog response is malformed');
  if (catalog.data.length > 10000) throw new RangeError('model catalog exceeds 10000 entries');
  const ids = new Set();
  for (const entry of catalog.data) {
    if (typeof entry?.id !== 'string' || !entry.id || encoder.encode(entry.id).length > 1024) continue;
    if (typeof entry.type === 'string' && entry.type.toLowerCase() !== 'language') continue;
    ids.add(entry.id);
  }
  return [...ids].sort();
}
