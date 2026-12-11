// Adapted from vercel-labs/fx sdk/types/skills-node.d.ts. See notices/fx-LICENSE.
import type { SkillRecord, SkillResource } from "./skills.mjs";
export { createSkillsAdapter } from "./skills.mjs";
export type { SkillRecord, SkillResource, SkillsAdapter } from "./skills.mjs";

export interface LoadSkillFileOptions<Tool = unknown> {
  readFile?: (path: string, encoding: "utf8") => string | Promise<string>;
  resources?: readonly SkillResource[];
  tools?: readonly Tool[];
}

export interface LoadedSkill<Tool = unknown> extends SkillRecord<Tool> {
  description: string;
  resources: readonly SkillResource[];
  tools: readonly Tool[];
}

export declare function loadSkillFile<Tool = never>(
  path: string,
  options?: LoadSkillFileOptions<Tool>,
): Promise<LoadedSkill<Tool>>;
