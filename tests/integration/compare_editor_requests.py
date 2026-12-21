"""Compare ordinary ACP request validation and advertised capabilities before opening a session."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


def requests():
    yield "initialize", {"protocolVersion": 1}
    methods = [
        "session/list", "session/load", "session/resume", "session/set_mode",
        "session/set_config_option", "session/close", "session/prompt",
        "session/cancel", "session/fork",
        "libfx/checkpoint", "libfx/snapshot", "libfx/restore", "libfx/restore_snapshot",
        "libfx/yield", "libfx/steer", "libfx/withdraw", "libfx/follow_up",
        "libfx/new", "libfx/handoff", "libfx/journal_open", "libfx/journal_images",
    ]
    for method in methods:
        for params in (
            None, [], 42, {}, {"sessionId": "missing"}, {"sessionId": 3},
            {"sessionId": "", "cwd": 32}, {"sessionId": "x", "mcpServers": "bad"},
            {"cursor": True}, {"cursor": "bad"}, {"cwd": None, "cursor": ""},
        ):
            yield method, params


def exchange(binary, cases):
    frames = "".join(
        json.dumps(dict(jsonrpc="2.0", id=i, method=method, params=params)) + "\n"
        for i, (method, params) in enumerate(cases)
    )
    with tempfile.TemporaryDirectory() as root:
        result = subprocess.run(
            [binary, "acp"], input=frames, cwd=root, check=True, text=True,
            capture_output=True, timeout=15, env={
                "HOME": root, "PATH": os.environ["PATH"], "AI_GATEWAY_API_KEY": "fixture",
                "GX_HOME": str(Path(root) / ".gx"), "FX_HOME": str(Path(root) / ".fx"),
            },
        )
    replies = {}
    for line in result.stdout.splitlines():
        packet = json.loads(line)
        index = packet["id"]
        if index in replies:
            raise AssertionError(f"Duplicate reply for {cases[index]}")
        replies[index] = packet
    if replies.keys() != set(range(len(cases))):
        raise AssertionError(f"Unexpected reply IDs from {binary}")
    # Build identity is application-specific. Compare the complete capability set.
    del replies[0]["result"]["agentInfo"]
    return replies


if __name__ == "__main__":
    cases = list(requests())
    expected = exchange(Path(sys.argv[1]).resolve() / "zig-out/bin/fx", cases)
    actual = exchange(Path(sys.argv[2]).resolve(), cases)
    for i, case in enumerate(cases):
        if expected[i] != actual[i]:
            raise AssertionError((case, expected[i], actual[i]))
    print(f"Matched {len(cases)} ACP replies")
