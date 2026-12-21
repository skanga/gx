/** A Go js/wasm filesystem containing the supplied files. Null creates an empty directory. */
export function createWorkspaceFS(files?: Readonly<Record<string, string | Uint8Array | null>>,
  options?: {writable?: boolean}): {
    /** Copy all files and directories so the host can inspect or restore them. */
    snapshot(): Record<string, Uint8Array | null>;
  };
