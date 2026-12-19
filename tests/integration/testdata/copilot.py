#!/usr/bin/env python3
"""Offline Copilot CLI peer for the gx terminal workflow."""
import json
import os
from pathlib import Path
import sys

home = Path(os.environ["GX_HOME"])
login = home / "fixture-login"
if sys.argv[1:] == ["login"]:
    login.parent.mkdir(parents=True, exist_ok=True)
    login.touch()
    sys.exit(0)

assert {"--headless", "--stdio", "--disable-builtin-mcps", "--no-custom-instructions"} <= set(sys.argv)
assert Path.cwd().name.startswith("gx-copilot-")


def write(**frame):
    payload = json.dumps(dict(jsonrpc="2.0", **frame)).encode()
    sys.stdout.buffer.write(b"Content-Length: %d\r\n\r\n" % len(payload) + payload)
    sys.stdout.buffer.flush()


def event(kind, **data):
    write(method="session.event", params={"sessionId": "fixture", "event": {"type": kind, "data": data}})


while header := sys.stdin.buffer.readline():
    length = int(header.split(b":")[1])
    assert sys.stdin.buffer.readline() == b"\r\n"
    request = json.loads(sys.stdin.buffer.read(length))
    params, method = request["params"], request["method"]

    def reply(**result):
        write(id=request["id"], result=result)

    if method == "connect":
        reply(ok=True, protocolVersion=4)
    elif method == "auth.getStatus":
        reply(isAuthenticated=login.exists())
    elif method == "models.list":
        reply(models=[{"id": "fixture"}, {"id": "disabled", "policy": {"state": "disabled"}}])
    elif method == "session.create":
        assert params["model"] in ("fixture", "auto") and params["requestPermission"]
        assert params["systemMessage"]["mode"] == "replace"
        assert not params["enableConfigDiscovery"] and not params["enableFileHooks"]
        tools = params["availableTools"]
        assert tools == [tool["name"] for tool in params["tools"] if tool["hasHandler"]]
        reply(sessionId="fixture")
    elif method == "session.tools.getCurrentMetadata":
        reply(tools=[{"name": name} for name in tools])
    elif method == "session.send":
        reply(messageId="1")
        messages = json.loads(params["prompt"])
        if "gx_read_file" in tools and messages[-1]["role"] == "user":
            event("assistant.message", content="", toolRequests=[
                {"name": "gx_read_file", "toolCallId": "read1", "arguments": {"path": "sample.txt"}}])
            continue
        if messages[-1]["role"] == "tool":
            assert messages[-1]["tool_call_id"] == "read1"
            assert "sample result" in messages[-1]["content"]
        event("assistant.message_delta", deltaContent="Copilot fixture complete.")
        event("assistant.message", content="Copilot fixture complete.")
        event("assistant.usage", inputTokens=12, outputTokens=3)
        event("session.idle")
    else:
        raise AssertionError(method)
