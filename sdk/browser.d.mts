export { listModels } from './models.mjs';
export { memory } from './durable.mjs';
export { createMemoryPersistence, FxFencedError, FxJournalVersionError } from './memory-persistence.mjs';
export { encodeXtermKeyEvent, xtermAdapter } from './xterm.mjs';
export type { GxListModelsOptions } from './models.mjs';
export type { Durability } from './durable.mjs';
export type { Persistence, MemoryPersistence, JournalRecord } from './memory-persistence.mjs';
export type { GxKeyEventLike, GxTerminalAdapter, GxXtermLike } from './xterm.mjs';
export { serveACP, type GxWasmOptions } from './wasm.mjs';
export { createWorkspaceFS } from './browser-workspace.mjs';

import type { GxAgentOptions, GxEngineOptions, GxEngine, GxModelChoice, GxPromptBlock } from './engine-types.mjs';
import type { GxWasmOptions } from './wasm.mjs';
export type { GxEngine, GxModelChoice, GxPromptBlock, GxTurn, GxTurnEvent, GxHostTool } from './engine-types.mjs';
type BrowserOptions<T> = T extends unknown ? Omit<T, 'nativeAddon' | 'provider' | 'sessionId' | 'systemPrompt' | 'handOffOnSigterm'> &
  Omit<GxWasmOptions, 'model' | 'instructions'> & { model: GxModelChoice } : never;
export function createGxEngine(options: BrowserOptions<GxEngineOptions>): Promise<GxEngine>;
export function createGxAgent(options: BrowserOptions<GxAgentOptions>): import('./durable.mjs').DurableAgent<
  string | readonly GxPromptBlock[], {model?: GxModelChoice; instructions?: string | readonly string[]}
>;
