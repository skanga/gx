// Adapted from vercel-labs/fx sdk/types/mcp.d.ts. See notices/fx-LICENSE.
export interface McpClient {
  listTools(params?: { cursor: string }): unknown;
  callTool(
    params: { name: string; arguments?: unknown; _meta?: { "libfx/correlationId": string } },
    resultSchema?: undefined,
    options?: { signal?: AbortSignal },
  ): unknown;
  getServerVersion?(): { name?: string } | undefined;
  readResource?(params: { uri: string }): unknown;
  getPrompt?(params: { name: string; arguments?: Record<string, string> }): unknown;
  close?(): unknown;
}

export interface McpAdapterOptions {
  serverName?: string;
  propagateCorrelation?: boolean;
  prefix?: string;
  resources?: readonly string[];
  prompts?: readonly (string | { name: string; arguments?: Record<string, string> })[];
}

export interface McpToolResult {
  type: "libfx.tool-result";
  text: string;
  images: { type: "image"; mimeType: string; data: string }[];
}

export interface McpToolContext {
  signal: AbortSignal;
  observation?: {
    mcp<T>(
      identity: { server: string | null; tool: string; correlationId?: string | undefined },
      run: (request: { correlationId: string | undefined }) => T | Promise<T>,
    ): Promise<T>;
  };
}

export interface McpTool {
  name: string;
  description: string;
  inputSchema: Record<string, unknown>;
  idempotent: boolean;
  execute(input: unknown, context: McpToolContext): Promise<string | McpToolResult>;
}

export interface McpAdapter {
  tools: McpTool[];
  instructions: string;
  close(): Promise<void>;
}

export declare function createMcpAdapter(client: McpClient, options?: McpAdapterOptions): Promise<McpAdapter>;
