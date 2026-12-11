// Adapted from vercel-labs/fx. See notices/fx-LICENSE.
export function normalizeObserve(options) {
  if (options.observe !== undefined && options.hooks !== undefined) {
    throw new TypeError("pass observe or hooks, not both; hooks is the old name of observe");
  }
  const name = options.observe === undefined ? "hooks" : "observe";
  const observer = options.observe === undefined ? options.hooks : options.observe;
  if (observer === undefined) return undefined;
  if (!observer || typeof observer !== "object" || Array.isArray(observer) || typeof observer.onEvent !== "function") {
    throw new TypeError(`${name} must be an object with onEvent()`);
  }
  if (observer.onError !== undefined && typeof observer.onError !== "function") throw new TypeError(`${name}.onError must be a function`);
  if (observer.captureContent !== undefined && typeof observer.captureContent !== "boolean") throw new TypeError(`${name}.captureContent must be a boolean`);
  const normalized = {
    captureContent: observer.captureContent === true,
    onEvent: observer.onEvent.bind(observer),
    ...(observer.onError === undefined ? {} : { onError: observer.onError.bind(observer) }),
    ...(observer.parent === undefined ? {} : { parent: { ...observer.parent } }),
  };
  if (normalized.parent !== undefined) {
    for (const field of ["rootSessionId", "sessionId", "turnId", "callId"]) {
      const id = normalized.parent[field];
      if (typeof id !== "string" || id.length === 0 || id.length > 1024) throw new TypeError(`${name}.parent.${field} must be a bounded identity`);
    }
  }
  return normalized;
}

// Observations of host-owned effects. Helpers call the effect exactly once,
// preserve its value/error, and never await an instrumentation callback.
function toolObservation(scope, callId, hooks, emit, signal) {
  const report = (error) => {
    try {
      Promise.resolve(hooks.onError?.(error)).catch(() => {});
    } catch {}
  };
  let next = 0;
  const id = () => `host:${scope.executionId}:${callId}:${++next}`;
  const publish = (type, data, content = {}) =>
    emit({
      ...scope,
      type,
      data,
      timestamp: Date.now(),
      contentCaptured: hooks.captureContent === true,
      contentTruncated: content.truncated === true,
    });
  const capture = () => {
    let remaining = 64 * 1024;
    return {
      truncated: false,
      text(value) {
        if (hooks.captureContent !== true || value == null) return undefined;
        value = String(value);
        let prefix = value.slice(0, remaining);
        if (prefix.length && /[\uD800-\uDBFF]/.test(prefix.at(-1))) prefix = prefix.slice(0, -1);
        const bytes = new TextEncoder().encode(prefix);
        let end = Math.min(bytes.length, remaining);
        while (end > 0 && end < bytes.length && (bytes[end] & 0xc0) === 0x80) end--;
        remaining -= end;
        this.truncated ||= prefix.length < value.length || end < bytes.length;
        return new TextDecoder().decode(bytes.subarray(0, end));
      },
    };
  };
  function terminal(end) {
    let ended = false;
    const finish = (...args) => {
      if (ended) return;
      ended = true;
      signal.removeEventListener("abort", abort);
      try {
        end(...args);
      } catch (error) {
        report(error);
      }
    };
    const abort = () => finish("cancelled", undefined);
    signal.addEventListener("abort", abort, { once: true });
    if (signal.aborted) abort();
    return finish;
  }
  // The same observer for a host-created child engine, which keeps the parent tool relationship.
  const childObserve = () => ({
    ...hooks,
    parent: {
      rootSessionId: scope.rootSessionId,
      sessionId: scope.sessionId,
      turnId: scope.turnId,
      callId,
    },
  });
  return {
    async wait(request, run) {
      if (
        !request ||
        !["approval", "question", "mcp_form", "mcp_url"].includes(request.kind) ||
        typeof run !== "function"
      )
        throw new TypeError("wait needs an input request and an effect");
      if (signal.aborted) return run();
      const requestId = id();
      const content = capture();
      content.truncated ||=
        (request.questions?.length ?? 0) > 128 ||
        (request.questions ?? [])
          .slice(0, 128)
          .some((question) => (question.options?.length ?? 0) > 128);
      publish(
        "wait.start",
        {
          requestId,
          kind: request.kind,
          callId,
          externalId: request.externalId ?? null,
          server: request.server ?? null,
          schemaJson: content.text(request.schemaJson),
          prompt: content.text(request.prompt),
          questionCount: request.questions?.length ?? 0,
          ...(hooks.captureContent === true
            ? {
                questions: (request.questions ?? []).slice(0, 128).map((question) => ({
                  question: content.text(question.question),
                  options: (question.options ?? []).slice(0, 128).map((option) => ({
                    label: content.text(option.label),
                    description: content.text(option.description),
                  })),
                })),
              }
            : {}),
        },
        content,
      );
      const finish = terminal((outcome, result, error) => {
        const content = capture();
        content.truncated ||= (result?.answers?.length ?? 0) > 128;
        publish(
          "wait.end",
          {
            requestId,
            outcome,
            error: error?.name ?? null,
            ...(hooks.captureContent === true
              ? {
                  answers: (result?.answers ?? [])
                    .slice(0, 128)
                    .map((answer) => content.text(answer)),
                }
              : {}),
          },
          content,
        );
      });
      try {
        const result = await run();
        let outcome = "accepted";
        try {
          outcome = result?.outcome ?? outcome;
        } catch (error) {
          report(error);
        }
        finish(outcome, result);
        return result;
      } catch (error) {
        finish(
          signal.aborted || error?.name === "AbortError"
            ? "cancelled"
            : error?.name === "TimeoutError"
              ? "timed_out"
              : "failed",
          undefined,
          error,
        );
        throw error;
      }
    },
    async mcp(identity, run) {
      if (signal.aborted) return run({ correlationId: identity.correlationId });
      const operationId = id();
      publish("mcp.start", {
        operationId,
        callId,
        server: identity.server ?? null,
        tool: identity.tool,
        transport: null,
      });
      if (identity.correlationId !== undefined)
        publish("mcp.request", {
          operationId,
          requestId: identity.correlationId,
          requestIdKind: "correlation",
        });
      const finish = terminal((status, error) =>
        publish("mcp.end", { operationId, status, error: error?.name ?? null }),
      );
      try {
        const result = await run({ correlationId: identity.correlationId });
        let status = "unknown";
        try {
          status = result?.isError ? "failure" : "success";
        } catch (error) {
          report(error);
        }
        finish(status);
        return result;
      } catch (error) {
        finish(signal.aborted || error?.name === "AbortError" ? "cancelled" : "failure", error);
        throw error;
      }
    },
    childObserve,
    /** @deprecated Use `childObserve()`. */
    childHooks: childObserve,
  };
}

export function sessionObserver(hooks, sessionId) {
  const scopes = new Map();
  function report(error) {
    try { Promise.resolve(hooks.onError?.(error)).catch(() => {}); } catch {}
  }
  function publish(event) {
    if (hooks.parent) {
      const parent = hooks.parent;
      event = { ...event, rootSessionId: parent.rootSessionId,
        ...(event.sessionId === sessionId() && event.parentSessionId == null ? {
          parentSessionId: parent.sessionId, parentTurnId: parent.turnId, parentCallId: parent.callId,
        } : {}) };
    }
    if (event.type === 'tool.start') {
      const {data, type, ...scope} = event;
      scopes.set(event.sessionId + ":" + data.call.callId, scope);
    } else if (event.type === 'tool.end') scopes.delete(event.sessionId + ":" + event.data.call.callId);
    else if (event.type === 'turn.end') {
      for (const [key, scope] of scopes) if (scope.executionId === event.executionId) scopes.delete(key);
    } else if (event.type === 'journal.error' && event.data.fenced) scopes.clear();
    try { Promise.resolve(hooks.onEvent(event)).catch(report); } catch (error) { report(error); }
  }
  return {
    publish,
    journal(type, data) {
      publish({version: 1, type, sessionId: sessionId(), rootSessionId: sessionId(),
        parentSessionId: null, sourceSessionId: null, workId: null, turnId: null, executionId: null,
        stepIndex: 0, timestamp: Date.now(), contentCaptured: false, contentTruncated: false, data});
    },
    tool(callId, signal) {
      const scope = scopes.get(sessionId() + ":" + callId);
      if (scope) return toolObservation(scope, callId, hooks, publish, signal);
    },
  };
}
