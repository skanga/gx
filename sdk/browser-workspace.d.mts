/** A Go js/wasm filesystem containing the supplied files. Null creates an empty directory. */
export function createWorkspaceFS(files?: Readonly<Record<string, string | Uint8Array | null>>): object;
