// Strict TypeScript consumer of the public SDK entry points.
import { xtermAdapter } from "./xterm.mjs";
import { createMcpAdapter, type McpClient } from "./mcp.mjs";
import { createSkillsAdapter, loadSkillFile, type SkillResource } from "./skills-node.mjs";

const client: McpClient = {
  listTools: () => [{ name: "diagram" }],
  callTool(params, _schema, options) {
    if (!options?.signal || !params._meta?.["libfx/correlationId"]) {
      throw new Error("missing call context");
    }
    return { content: [{ type: "image", data: "YQ==", mimeType: "image/png" }] };
  },
};
const adapter = await createMcpAdapter(client, { propagateCorrelation: true });
const skill = await loadSkillFile("SKILL.md", {
  readFile: () => "# Draw a diagram",
  resources: [{ uri: "memory:example", text: "figure" }] satisfies SkillResource[],
  tools: adapter.tools,
});
const combined = createSkillsAdapter([skill]);
const result = await combined.tools[0]!.execute({}, { signal: new AbortController().signal });
if (typeof result === "string" || result.images[0]?.data !== "YQ==") {
  throw new Error("missing tool image");
}
const mixed = createSkillsAdapter([skill, {
  name: "provider tools", instructions: "", tools: [{ name: "web_search", providerExecuted: true as const }],
}]);
for (const tool of mixed.tools) {
  if ("providerExecuted" in tool) {
    const hosted: true = tool.providerExecuted;
    if (!hosted) throw new Error("missing provider tool");
  } else if (!tool.execute) {
    throw new Error("missing host tool");
  }
}
await adapter.close();

if (false) {
  // @ts-expect-error A correlation preference must be boolean.
  await createMcpAdapter(client, { propagateCorrelation: "yes" });
  // @ts-expect-error Resource bodies must be text.
  createSkillsAdapter([{ name: "broken", instructions: "", resources: [{ uri: "a", text: 1 }] }]);
}

const screen: string[] = [];
const terminal = xtermAdapter({
  cols: 80, rows: 24,
  write(text) { screen.push(text); },
  onData() { return { dispose() {} }; },
  onResize() { return { dispose() {} }; },
});
terminal.write(new TextEncoder().encode("gx> "));
if (screen.join("") !== "gx> ") throw new Error("missing terminal output");
