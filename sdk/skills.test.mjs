import assert from "node:assert/strict";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { createSkillsAdapter } from "./skills.mjs";
import { loadSkillFile } from "./skills-node.mjs";

test("disk and in-memory skills produce the same instructions and host tools", async (t) => {
  const dir = await mkdtemp(join(tmpdir(), "gx-skills-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const file = join(dir, "SKILL.md");
  await writeFile(file, "---\nname: concise-review\ndescription: Review briefly\n---\nInclude SKILL_SENTINEL.\n");
  const tool = { name: "review", execute: () => "reviewed" };
  const options = { resources: [{ uri: 'memory://a&"b', text: "RESOURCE_SENTINEL" }], tools: [tool] };
  const disk = createSkillsAdapter([await loadSkillFile(file, options)]);
  const memory = createSkillsAdapter([{ name: "concise-review", description: "Review briefly",
    instructions: "Include SKILL_SENTINEL.", ...options }]);
  assert.deepEqual(disk, memory);
  assert.equal(disk.instructions, '<skill name="concise-review">\n<description>Review briefly</description>\nInclude SKILL_SENTINEL.\n<resource uri="memory://a&amp;&quot;b">\nRESOURCE_SENTINEL\n</resource>\n</skill>');
  assert.equal(disk.tools[0].execute(), "reviewed");
});

test("skill limits apply to the combined UTF-8 output", () => {
  const record = { name: "one", instructions: "" };
  assert.throws(() => createSkillsAdapter([record, record]), /duplicate/);
  assert.throws(() => createSkillsAdapter(Array(65)), /64 records/);
  const remaining = 65536 - Buffer.byteLength(createSkillsAdapter([record]).instructions);
  record.instructions = "é".repeat(Math.floor((remaining - 1) / 2)) + "x".repeat((remaining - 1) % 2);
  assert.equal(Buffer.byteLength(createSkillsAdapter([record]).instructions), 65536);
  record.instructions += "x";
  assert.throws(() => createSkillsAdapter([record]), RangeError);
});
