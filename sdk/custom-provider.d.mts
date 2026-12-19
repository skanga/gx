import type { ProviderSpec } from "./subscription.mjs";

export interface CustomModel {
  contextWindow?: number;
  maxOutputTokens?: number;
  supportsToolUse?: boolean;
  supportsVision?: boolean;
  outputLimitField?: "max_tokens" | "max_completion_tokens";
  request?: Record<string, unknown>;
  reasoningEfforts?: Record<string, Record<string, unknown>>;
}

export declare function customProviderDefinition(provider: {
  name: string;
  baseUrl: string;
  models?: Record<string, CustomModel>;
  modelDefaults?: CustomModel;
  titleModel?: string;
  visionModel?: string;
}): { name: string; chatUrl: string; json: string };

export declare function customProviderSpec(
  definition: ReturnType<typeof customProviderDefinition>,
  sessionId: () => string | undefined,
): ProviderSpec;
