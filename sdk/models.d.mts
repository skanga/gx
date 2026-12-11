export interface GxListModelsOptions {
  apiKey: string;
  fetch?: typeof globalThis.fetch;
}
export function listModels(options: GxListModelsOptions): Promise<string[]>;
