// Adapted from vercel-labs/fx. See notices/fx-LICENSE.
export interface GxWaitRequest {
  kind: "approval" | "question" | "mcp_form" | "mcp_url";
  externalId?: string | number;
  server?: string;
  prompt?: string;
  schemaJson?: string;
  questions?: { question: string; options?: { label: string; description?: string }[] }[];
}

export interface GxWaitResponse<T = unknown> {
  outcome: "accepted" | "denied" | "cancelled" | "failed" | "timed_out";
  answers?: string[];
  value?: T;
}

export interface GxToolObservation {
  /** Calls the host effect once and preserves its response/error. Never makes a permission decision. */
  wait<T>(request: GxWaitRequest, run: () => GxWaitResponse<T> | Promise<GxWaitResponse<T>>): Promise<GxWaitResponse<T>>;
  /** Used by the MCP adapter to bind a remote call to this tool invocation. */
  mcp<T>(identity: { server: string | null; tool: string; correlationId?: string | undefined }, run: (request: { correlationId: string | undefined }) => T | Promise<T>): Promise<T>;
  /** Pass this as `observe` to a host-created child engine to retain the parent tool relationship. */
  childObserve(): GxObserve;
  /** @deprecated Use `childObserve()`. */
  childHooks(): GxHooks;
}

export interface GxObserve {
  /** Parent of a host-created child engine. Normally supplied by `context.observation.childObserve()`. */
  parent?: { rootSessionId: string; sessionId: string; turnId: string; callId: string };
  /** Include bounded messages, instructions, tool arguments/results, and schemas. Default false. */
  captureContent?: boolean;
  /** Called in event order, but returned promises are not awaited. The host owns buffering and flushing. */
  onEvent(event: GxHookEvent): void | Promise<void>;
  /** Receives callback throws and rejected promises. Errors here are contained too. */
  onError?(error: unknown): void | Promise<void>;
}

/** @deprecated Use `GxObserve`. `hooks` is the old name of the `observe` option. */
export type GxHooks = GxObserve;

/** An authoritative model call identity, with no provider replay or credentials. */
export interface GxHookToolCall {
  callId: string;
  name: string;
  provenance: "fx_local" | "provider_executed";
  /** Present only with content capture. May be a truncated JSON string. */
  argumentsJson?: string | null;
}

export interface GxHookMessage {
  role: "system" | "user" | "assistant" | "tool";
  content?: string | null;
  toolCallId: string | null;
  toolName: string | null;
  toolResultStatus: "success" | "failure" | null;
  imageCount: number;
  toolCalls: GxHookToolCall[];
}

interface GxHookEnvelope {
  version: 1;
  sessionId: string;
  rootSessionId: string;
  parentSessionId: string | null;
  sourceSessionId: string | null;
  workId: string | null;
  parentTurnId?: string;
  parentCallId?: string;
  /** Stable host turn ID; null for session-scoped journal receipts. */
  turnId: string | null;
  /** Fresh for each execution/resume, not a trace or durable operation ID. */
  executionId: string | null;
  /** One-based within this execution, or 0 outside a step. */
  stepIndex: number;
  /** Milliseconds since the epoch, sampled at the semantic boundary. */
  timestamp: number;
  contentCaptured: boolean;
  /** A content budget or collection limit omitted information. */
  contentTruncated: boolean;
}

/** Versioned execution facts. The host chooses topology, conventions, redaction, and export. */
export type GxHookEvent = GxHookEnvelope & (
  | { type: "turn.start"; data: { resumed: boolean; input?: string | null } }
  | { type: "turn.end"; data: { outcome: "completed" | "interrupted" | "failed" | "paused" | "yielded" | "cancelled" | "fenced"; error: string | null; handoff?: boolean } }
  | { type: "step.start" | "step.end"; data: Record<string, never> }
  | { type: "model.start"; data: {
    /** Scoped to executionId. Retries have distinct IDs. */
    modelCallId: number;
    parentCallId: string | null;
    purpose: "agent" | "compaction" | "vision" | "title" | "permission_review" | "auxiliary";
    model: string; toolChoice: string; maxOutputTokens: number | null; messageCount: number;
    instructions?: GxHookMessage[]; messages?: GxHookMessage[];
    toolsJson?: string | null;
    tools: { name: string; description?: string | null; inputSchemaJson?: string | null }[];
  } }
  | { type: "model.admitted" | "model.output_start"; data: { modelCallId: number } }
  | { type: "model.end"; data: {
    modelCallId: number; error: string | null; cancelled: boolean; output?: string | null;
    finishReason?: string | null; generationId?: string | null; provider?: string | null;
    usage?: { inputTokens: number | null; outputTokens: number | null; cacheReadTokens: number | null; cacheWriteTokens: number | null; reasoningTokens: number | null };
    toolCalls?: GxHookToolCall[];
  } }
  | { type: "tool.start"; data: { call: GxHookToolCall; rerun: boolean } }
  | { type: "permission.start"; data: { call: GxHookToolCall } }
  | { type: "tool.end"; data: {
    call: GxHookToolCall; output?: string | null; status: "success" | "failure" | "cancelled"; error: string | null;
    usage?: { inputTokens: number; outputTokens: number; webSearchRequests: number };
  } }
  | {
      /** `tool.result`: acceptance into conversation memory, not proof of durable storage. */
      type: "tool.result";
      data: { call: GxHookToolCall; output?: string | null; status: "success" | "failure" };
    }
  | {
      /** `permission.end`: permission evaluation can complete without a human prompt. */
      type: "permission.end";
      data: { call: GxHookToolCall; decision: "once" | "always" | "deny" | "policy_denied" | "permission_required" | null; error: string | null };
    }
  | { type: "wait.start"; data: { requestId: number | string; kind: GxWaitRequest["kind"]; callId: string | null; externalId: string | number | null; server: string | null; prompt?: string | null; schemaJson?: string | null; questionCount: number; questions?: { question: string; submission?: "none" | "input" | "choice"; options: { label: string; description?: string | null }[] }[] } }
  | { type: "wait.end"; data: { requestId: number | string; outcome: GxWaitResponse["outcome"]; error: string | null; answers?: string[] } }
  | { type: "mcp.start"; data: { operationId: number | string; callId: string | null; server: string | null; tool: string; transport: string | null } }
  | { type: "mcp.request"; data: { operationId: number | string; requestId: number | string; requestIdKind: "jsonrpc" | "engine" | "correlation" } }
  | {
      type: "mcp.end";
      data: {
        operationId: number | string;
        /** The value `input_required` is deprecated: fx no longer sends it, because its engine answers an `input_required` round itself. The value stays in this type only so that existing checks still compile. */
        status: "success" | "failure" | "cancelled" | "input_required" | "unavailable" | "unknown";
        error: string | null;
      };
    }
  | {
      /** `delegation`: the dispatch, outcome, and feedback of work that the subagent tool starts. A session made by `createGxAgent()` or `createGxEngine()` isn't offered that tool and never emits this event; ACP sessions that set `_meta.fx.hooks` emit it when the model delegates work. */
      type: "delegation";
      data: { callId: string; childSessionId: string; workId: string; operationId: string | null; phase: "dispatched" | "completed" | "replayed" | "failed" | "cancelled" | "feedback_queued" | "feedback_applied" | "feedback_not_applied" };
    }
  | {
      /** `journal.commit`: emitted only after append resolves and its cursor validates. */
      type: "journal.commit";
      data: { cursor: string; firstSeq: number | null; lastSeq: number | null; eventCount: number };
    }
  | { type: "journal.restore"; data: { cursor: string | null; lastSeq: number; resumable: boolean; openTurnId: string | null; lastTurnId: string | null } }
  | { type: "journal.error"; data: { error: string; fenced: boolean } }
);
