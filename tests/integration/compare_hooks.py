"""Compare hook inventory, diagnostics and extension discovery without running hooks."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


def documents():
    command = {"type": "command", "command": "true"}
    events = """
        SessionStart SessionEnd UserPromptSubmit InstructionsLoaded PreModelRequest PostModelRequest
        PreToolUse PermissionRequest PermissionDenied PostToolUse PostToolUseFailure PostToolBatch
        Stop StopFailure Interrupt SubagentStart SubagentStop PreCompact PostCompact Notification
        ConfigChange PreModelSwitch PostModelSwitch UnknownEvent
    """
    for event in events.split():
        yield {"hooks": {event: [{"hooks": [command]}]}}
    for key, values in {
        "timeout": [0, 1, 0.25, -1, "2", 1000000, None],
        "command": ["", " ", ["true"], None],
        "type": ["prompt", "agent", "mcp_tool", "http", "unknown"],
        "args": [[], ["x", "y"], [1], "x"],
        "on_failure": ["block", "continue", "proceed", "bad"],
        "async": [True, False, 1],
        "id": ["name", "", "two words"],
    }.items():
        for value in values:
            entry = {**command, key: value}
            yield {"hooks": {"PreToolUse": [{"matcher": "read_file", "hooks": [entry]}]}}
    for matcher in ("*", "", "read_file|edit_file", "^read_.*", "[", None, 1):
        yield {"hooks": {"PreToolUse": [{"matcher": matcher, "hooks": [command]}]}}
    for invalid in ([], None, 1, {"Stop": None}, {"PreToolUse": [1]}):
        yield {"hooks": invalid}


def inspect(binary, name, root):
    home = root / name
    home.mkdir()
    env = {"HOME": str(root), "PATH": os.environ["PATH"], name.upper() + "_HOME": str(home)}
    (home / "settings.json").write_text('{"experimental":{"hooks":true,"mods":true}}')

    def run(*args):
        proc = subprocess.run([binary, *args, "--json"], cwd=root, env=env, timeout=10,
                              stdin=subprocess.DEVNULL, text=True, capture_output=True)
        body = proc.stdout.replace(str(home), "$HOME").replace("gx ", "fx ")
        return proc.returncode, json.loads(body)

    yield run("mods", "list")
    pack = root / "pack"
    pack.mkdir(exist_ok=True)
    agents = pack / "agents" / "review"
    agents.mkdir(parents=True, exist_ok=True)
    (agents / "profile.json").write_text('{"description":"Check changes","tools":["read_file"]}')
    for args in (("add", str(pack), "--yes"), ("disable", "sample"), ("enable", "sample"),
                 ("update", "sample", "--yes"), ("remove", "sample")):
        version = "1.1" if args[0] == "update" else "1.0"
        (pack / "mod.json").write_text(json.dumps({"name": "sample", "version": version}))
        subprocess.run([binary, "mod", *args], cwd=root, env=env, timeout=10, check=True,
                       stdin=subprocess.DEVNULL, capture_output=True)
        yield run("mod", "list")
        if args[0] != "remove":
            yield run("mod", "show", "sample")
    for doc in documents():
        (home / "hooks.json").write_text(json.dumps(doc))
        yield run("hook", "list")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp).resolve()
        expected = inspect(Path(sys.argv[1]).resolve() / "zig-out/bin/fx", "fx", root)
        actual = inspect(Path(sys.argv[2]).resolve(), "gx", root)
        for count, (left, right) in enumerate(zip(expected, actual, strict=True), 1):
            if left != right:
                raise AssertionError((count, left, right))
        print(f"Matched {count} hook and extension scenarios")
