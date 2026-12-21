"""Compare ACP session/load updates with a local fx build and its saved fixtures."""
import argparse
import asyncio
import json
import os
from pathlib import Path
import subprocess
import tempfile

from compare_legacy import prepare


def replay(binary, workspace, profile, session_id):
    requests = [
        ("initialize", {"protocolVersion": 1}),
        ("session/load", {"cwd": str(workspace), "sessionId": session_id, "mcpServers": []}),
    ]
    lines = [json.dumps(dict(jsonrpc="2.0", id=i, method=method, params=params))
             for i, (method, params) in enumerate(requests, 1)]
    # Closing stdin during catalog discovery cancels session/load. Keep it
    # open until its reply, just as a connected editor would.
    async def exchange(diagnostics):
        proc = await asyncio.create_subprocess_exec(
            binary, "acp", cwd=workspace, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            stderr=diagnostics,
            env={"PATH": os.environ["PATH"], "HOME": str(workspace),
                 "GX_HOME": str(profile), "AI_GATEWAY_API_KEY": "fixture",
                 "GX_GATEWAY_BASE_URL": "http://127.0.0.1:1",
                 "FX_GATEWAY_BASE_URL": "http://127.0.0.1:1"},
            limit=32 << 20,
        )
        packets = []
        try:
            proc.stdin.write(("\n".join(lines) + "\n").encode())
            await proc.stdin.drain()
            while line := await proc.stdout.readline():
                packet = json.loads(line)
                packets.append(packet)
                if packet.get("id") == 2 or "error" in packet:
                    proc.stdin.close()
            if await proc.wait():
                raise subprocess.CalledProcessError(proc.returncode, [binary, "acp"])
            return packets
        finally:
            if proc.returncode is None:
                proc.kill()
                await proc.wait()

    with tempfile.TemporaryFile() as diagnostics:
        try:
            packets = asyncio.run(asyncio.wait_for(exchange(diagnostics), timeout=15))
            return replay_updates(packets, session_id)
        except Exception as exc:
            diagnostics.seek(0)
            detail = diagnostics.read(4096).decode(errors="replace")
            raise AssertionError(f"{binary} replay of {session_id} failed: {exc}\n{detail}") from exc


def replay_updates(packets, session_id):
    replies = set()
    updates = []
    ids = {}
    for packet in packets:
        if "result" in packet:
            replies.add(packet["id"])
            continue
        if packet.get("method") != "session/update" or packet["params"]["sessionId"] != session_id:
            raise AssertionError(f"Unexpected ACP packet {packet}")
        update = packet["params"]["update"]
        # Preserve grouping across text and image chunks while ignoring random IDs.
        if "messageId" in update:
            update["messageId"] = ids.setdefault(update["messageId"], len(ids))
        updates.append(update)
    if replies != {1, 2} or not updates:
        raise AssertionError(f"Incomplete replay of {session_id}")
    return updates


def compare_updates(label, expected, actual):
    for index, (want, got) in enumerate(zip(expected, actual), 1):
        if want != got:
            fields = sorted(k for k in want.keys() | got.keys()
                            if k not in want or k not in got or want[k] != got[k])
            key = fields[0]
            raise AssertionError(
                f"{label} update {index} ({want.get('sessionUpdate')}) differs in {fields}. "
                f"fx {key}={repr(want.get(key))[:400]}, gx {key}={repr(got.get(key))[:400]}")
    if len(expected) != len(actual):
        raise AssertionError(f"{label} expected {len(expected)} updates, got {len(actual)}")


def tool_cases():
    for name in (
        "shell edit_file write_file glob_files grep_files web_fetch web_search monitor "
        "subagent ask_user_question vision install_skill skill toolbox read_tool_result "
        "terminal run_command mcp_demo_echo"
    ).split():
        yield name, {}
    for action in ("list", "message", "close", "wait", "spawn", "status", "report", "stop"):
        yield "subagent", {"request": {"action": action, "agent": "foo"}}
    yield "subagent", {"action": "message", "agent": "foo", "message": "check   tests"}
    yield "subagent", {"action": "close", "agents": ["a", "b"]}
    yield "shell", {"session_id": "abc"}
    yield "shell", {"session_id": "abc", "chars": "y"}
    yield "shell", {"action": "interact", "chars": " "}
    yield "shell", {"action": "stop"}
    yield "toolbox", {"run": "read_file", "arguments": {"path": "a"}}
    yield "toolbox", {"open": "shell"}
    yield "toolbox", {"search": "a"}
    yield "toolbox", {"run": "shell", "arguments": None}
    yield "toolbox", {"open": "skill", "resource": "guide.md", "offset": 3}
    yield "toolbox", {"run": "mcp_demo_echo", "arguments": {"text": "hi"}}
    yield "edit_file", {"path": "main.go", "old_string": "a", "new_string": "b"}
    yield "write_file", {"path": "main.go", "content": "hello"}
    yield "grep_files", {"pattern": "hello", "path": "src"}
    yield "glob_files", {"pattern": "**/*.go"}
    yield "ask_user_question", {"question": "secret?", "maskInput": True}
    yield "read_tool_result", {"handle": "T001"}
    yield "read_tool_result", {"request": {"search": "tests"}}


def compare_tools(source, fx, gx):
    # Change only the call and result names and call arguments in disposable copies.
    # Keep the terminal output fixed to exercise fallback rendering across tools.
    for count, (name, arguments) in enumerate(tool_cases(), 1):
        with tempfile.TemporaryDirectory() as tmp:
            workspace = Path(tmp)
            streams = []
            for binary, profile in ((fx, workspace / ".fx"), (gx, workspace / ".gx")):
                prepare(source, profile)
                path = next(profile.rglob("session.json"))
                meta = json.loads(path.read_bytes())
                meta["workspace_root"] = tmp
                path.write_text(json.dumps(meta))
                events = path.with_name("events.jsonl")
                rows = [json.loads(line) for line in events.read_bytes().splitlines()]
                rows[1]["event"]["tool_call"].update(
                    tool_name=name, arguments_json=json.dumps(arguments))
                rows[2]["event"]["tool_result"]["tool_name"] = name
                events.write_text("".join(json.dumps(row) + "\n" for row in rows))
                streams.append(replay(binary, workspace, profile, meta["id"]))
            expected, actual = streams
            displayed = name
            if name == "toolbox" and isinstance(arguments.get("arguments"), dict):
                displayed = arguments["run"]
            if not any(u.get("sessionUpdate") == "tool_call" and u.get("name") == displayed
                       and u.get("status") == "pending" for u in expected):
                raise AssertionError(f"Missing fx tool call for {name} {arguments}")
            compare_updates(f"{name} {arguments}", expected, actual)
    print(f"{count} tool cases matched")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("fx", type=Path)
    parser.add_argument("gx", type=Path)
    args = parser.parse_args()
    fx = args.fx.resolve()
    fixtures = fx / "tests/fixtures/v1-sessions"
    groups = json.loads((fixtures / "manifest.json").read_bytes())["kinds"]
    for name, ids in groups.items():
        with tempfile.TemporaryDirectory() as tmp:
            workspace = Path(tmp)
            for profile in (workspace / ".fx", workspace / ".gx"):
                prepare(fixtures / name, profile)
                for path in profile.rglob("session.json"):
                    meta = json.loads(path.read_bytes())
                    meta["workspace_root"] = str(workspace)
                    path.write_text(json.dumps(meta))
            expected = replay(fx / "zig-out/bin/fx", workspace, workspace / ".fx", ids[0])
            actual = replay(args.gx.resolve(), workspace, workspace / ".gx", ids[0])
            compare_updates(name, expected, actual)
            print(f"{name} matched {len(actual)} updates")

    compare_tools(fixtures / "terminal", fx / "zig-out/bin/fx", args.gx.resolve())


if __name__ == "__main__":
    main()
