import assert from "node:assert/strict";
import { test } from "node:test";
import { createMcpAdapter } from "./mcp.mjs";

test("host-selected resources, prompts and paginated tools", async () => {
  const calls = [];
  const controller = new AbortController();
  let closed = 0;
  const adapter = await createMcpAdapter({
    listTools: async (page) => page ? { tools: [{ name: "echo-" }] } :
      { tools: [{ name: "echo." }, { name: "echo_" }], nextCursor: "next" },
    async readResource({ uri }) {
      calls.push(uri);
      return { contents: [{ uri, text: "project context" }, { uri, blob: "AA==" }] };
    },
    async getPrompt(params) {
      calls.push(params);
      return { messages: [{ content: { type: "text", text: "answer briefly" } }] };
    },
    async callTool(params, schema, { signal }) {
      calls.push(params);
      assert.equal(signal, controller.signal);
      assert.equal(schema, undefined);
      return { content: [{ type: "text", text: "echoed" }] };
    },
    close() { closed++; },
  }, { resources: ["memory://fixture"], prompts: [{ name: "style", arguments: { format: "short" } }] });
  assert.match(adapter.instructions, /<mcp_resource>\nproject context\n\[Non-text MCP context/);
  assert.match(adapter.instructions, /<mcp_prompt>\nanswer briefly\n<\/mcp_prompt>$/);
  assert.deepEqual(adapter.tools.map(t => t.name), ["echo_", "echo__2", "echo-"]);
  assert.equal(await adapter.tools[0].execute({ value: 42 }, { signal: controller.signal }), "echoed");
  assert.deepEqual(calls, ["memory://fixture", { name: "style", arguments: { format: "short" } },
    { name: "echo.", arguments: { value: 42 } }]);
  await Promise.all([adapter.close(), adapter.close()]);
  assert.equal(closed, 1);
});

test("enforces the instruction limit in UTF-8 bytes including markup", async () => {
  const wrapper = "<mcp_resource>\n\n</mcp_resource>";
  let body = "é".repeat(Math.floor((65536 - wrapper.length) / 2));
  body += "x".repeat(65536 - wrapper.length - Buffer.byteLength(body));
  const client = { listTools: () => [], callTool() {}, readResource: () => ({ contents: [{ text: body }] }) };
  const options = { resources: ["memory://limit"] };
  assert.equal(Buffer.byteLength((await createMcpAdapter(client, options)).instructions), 65536);
  body += "x";
  await assert.rejects(createMcpAdapter(client, options), /65536/);
});
