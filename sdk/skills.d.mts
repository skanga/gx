// Adapted from vercel-labs/fx sdk/types/skills.d.ts. See notices/fx-LICENSE.
export interface SkillResource {
  uri: string;
  text: string;
}

export interface SkillRecord<Tool = unknown> {
  name: string;
  instructions: string;
  description?: string;
  resources?: readonly SkillResource[];
  tools?: readonly Tool[];
}

export interface SkillsAdapter<Tool = unknown> {
  instructions: string;
  tools: Tool[];
}

type RecordTool<Record> = Record extends { tools?: readonly (infer Tool)[] } ? Tool : never;

export declare function createSkillsAdapter<Record extends SkillRecord>(
  records: readonly Record[],
): SkillsAdapter<RecordTool<Record>>;
