"""Line-delimited MCP fixture used by the gx terminal workflow."""
import json
import os
from pathlib import Path
import sys
import time


def send(message):
    print(json.dumps(dict(jsonrpc="2.0", **message)), flush=True)


for line in sys.stdin:
    msg = json.loads(line)
    method = msg["method"]
    with Path(os.environ["WIRE"]).open("a") as wire:
        print(method, file=wire)
    mode = os.environ["MODE"]
    if method == "server/discover":
        assert "GX_FIXTURE_PRIVATE" not in os.environ
        assert os.getcwd() == os.environ["EXPECTED_DIR"]
        assert msg["params"]["_meta"]["io.modelcontextprotocol/clientInfo"]["name"] == "gx"
        if mode == "stall":
            time.sleep(60)
        if mode == "legacy":
            send(dict(id=msg["id"], error={"code": -32601, "message": "Method not found"}))
        else:
            send(dict(id=msg["id"], result={"resultType": "complete", "supportedVersions": ["2026-07-28"], "capabilities": {"tools": {}}}))
    elif method == "initialize":
        send(dict(id=msg["id"], result={"protocolVersion": "2025-03-26", "serverInfo": {"name": "fixture"}, "capabilities": {"tools": {}}}))
    elif method == "tools/list":
        if mode == "refuse":
            print('{"jsonrpc":"2.0","id":%d,"result":{"resultType":"complete","tools":[],"tools":[]}}' % msg["id"], flush=True)
            continue
        tool = {"name": "echo", "description": " Echo text.\nMore.", "inputSchema": {"type": "object"}}
        result = {"resultType": "complete", "tools": [tool]}
        if "cursor" not in msg["params"]:
            result["nextCursor"] = "another"
        else:
            result["tools"].append(dict(tool, name="second"))
        send(dict(id=msg["id"], result=result))
    elif method == "tools/call":
        assert msg["params"]["name"] == "echo"
        args = msg["params"]["arguments"]
        assert args == {"text": "hello", "count": 3, "items": ["x", 2]}
        result = {"content": [{"type": "text", "text": "STDIO_ECHO_OK"}]}
        if mode != "legacy":
            result["resultType"] = "complete"
        send(dict(id=msg["id"], result=result))
