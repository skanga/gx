/** The parts of a keyboard event `encodeXtermKeyEvent()` reads. */
export interface GxKeyEventLike {
  readonly type: string;
  readonly key: string;
  readonly altKey: boolean;
  readonly ctrlKey: boolean;
  readonly shiftKey: boolean;
  readonly metaKey: boolean;
}

/** The parts of an xterm.js `Terminal` `xtermAdapter()` uses. */
export interface GxXtermLike {
  readonly cols: number;
  readonly rows: number;
  write(data: string): void;
  onData(callback: (data: string) => void): { dispose(): void };
  onResize(callback: (size: { cols: number; rows: number }) => void): { dispose(): void };
  attachCustomKeyEventHandler?(handler: (event: GxKeyEventLike) => boolean): void;
  hasSelection?(): boolean;
  readonly element?: unknown;
  readonly modes?: { readonly mouseTrackingMode?: string };
}

export interface GxTerminalAdapter {
  readonly cols: number;
  readonly rows: number;
  write(data: Uint8Array | string): void;
  onData(callback: (data: string) => void): () => void;
  onKeyData(callback: (data: string) => void): () => void;
  onResize(callback: (size: { cols: number; rows: number }) => void): () => void;
}

/** Connects an xterm.js terminal to a gx terminal transport. */
export declare function xtermAdapter(term: GxXtermLike): GxTerminalAdapter;

/** The terminal input for a browser keyboard shortcut the composer handles, or null. */
export declare function encodeXtermKeyEvent(event: GxKeyEventLike): string | null;
