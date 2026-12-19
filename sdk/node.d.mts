export { libgxApiVersion, gxSdkApiVersion, supportsJspi } from './api-version.mjs';
export type { GxObserve, GxToolObservation, GxHookEvent } from './observation.mjs';
export { memory, wakeHandler } from './durable.mjs';
export type { Durability } from './durable.mjs';
export { encodeXtermKeyEvent, xtermAdapter } from './xterm.mjs';
export type { GxKeyEventLike, GxTerminalAdapter, GxXtermLike } from './xterm.mjs';

import type { Duplex } from 'node:stream';

export { createMemoryPersistence, FxFencedError, FxJournalVersionError } from './memory-persistence.mjs';
export type { Persistence, MemoryPersistence, JournalRecord } from './memory-persistence.mjs';
export { listModels } from './models.mjs';
export type { GxListModelsOptions } from './models.mjs';

export interface GxBackendOptions {
  backend?: 'auto' | 'native' | 'wasm';
  nativeAddon?: string | URL | object | false;
  wasm?: import('./wasm.mjs').GxWasmSource;
}
export interface GxBackendInfo {
  surface: 'agent' | 'terminal';
  backend: 'native' | 'wasm' | 'unavailable';
  attempts: Array<{
    backend: 'native' | 'wasm';
    available: boolean;
    reason: { code: string; message: string; causeCode?: string | number } | null;
  }>;
}
export function getBackendInfo(options?: GxBackendOptions & {surface?: 'agent' | 'terminal'}): Promise<GxBackendInfo>;
type TerminalFactory = typeof import('./browser.mjs').createGxTerminal;
export function createGxTerminal(options: GxBackendOptions & Omit<Parameters<TerminalFactory>[0], 'wasm'>): ReturnType<TerminalFactory>;

export type * from './engine-types.mjs';
import type { GxCoreOptions, GxEngineOptions, GxEngine, GxAgentOptions, GxPromptBlock, GxModelChoice } from './engine-types.mjs';

export function openCore(options: GxCoreOptions): Duplex;
export function createGxEngine(options: GxEngineOptions): Promise<GxEngine>;

export function createGxAgent(options: GxAgentOptions): import('./durable.mjs').DurableAgent<
  string | readonly GxPromptBlock[], { model?: GxModelChoice; instructions?: string | readonly string[] }
>;
