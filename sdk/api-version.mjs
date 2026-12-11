// The public agent API and the lower-level streaming engine are versioned separately.
export const libgxApiVersion = 3;
export const gxSdkApiVersion = 2;

export function supportsJspi() {
  return typeof globalThis.WebAssembly?.Suspending === 'function' &&
    typeof globalThis.WebAssembly?.promising === 'function';
}
