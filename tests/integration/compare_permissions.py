"""Compare effective permission modes and ordered rules in disposable profiles."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


def scenarios(workspace):
    for mode in ("auto", "AsK", "YoLo", "FULL-ACCESS", "full access"):
        for override in (None, "ask", "AUTO", "full-access"):
            yield {"permission_mode": mode}, override
            yield {"permission_mode": "auto", "workspaces": {workspace: {"permission_mode": mode}}}, override
    for policy in (
        "Allow", "ASK", "deny", {}, {"*": "deny", "read": "allow"},
        {"read": {"*": "DENY", "notes/**": "allow"}, "edit": "Ask"},
        {"shell": "deny", "monitor": "allow", "terminal": {"monitor": "ask"}},
        {"bash": {"git *": "ask", "git status": "allow"}, "run_command": "deny"},
        {"mcp_*": "deny", "mcp_fixture_echo": {"*": "aLLoW"}},
        {"vision": {"*.png": "ask"}, "web_search": "deny"},
        {"web_fetch": {"domain:example.com": "allow", "domain:*.test": "deny"}},
        {"url": {"https://example.com/*": "allow"}, "skill": {"source#skill": "deny"}},
        {"url": {"https://example.com/docs/**": "allow", "https://example.com/docs/private/*": "deny"}},
        {"url": "allow", "web_fetch": {"domain:example.com": "ask"}},
        {"web_fetch": {"domain:[::1]": "deny", "domain:EXAMPLE.COM.": "ask"}},
        {"mcp_fixture_*": "deny", "mcp_fixture_list": {"mcp_fixture_list": "allow"}},
        {"mcp_?_echo": {"*": "ask", "mcp_a_echo": "deny"}},
        {"mcp_fixture_echo": {"*": "deny", "mcp_fixture_echo": "ask"}, "mcp_*": "allow"},
        {"toolbox": "ask", "read_tool_result": "deny", "subagent": "allow"},
        {" read\t": {" *\n": "ask", "\u00a0*\u00a0": "allow"}},
        {"\u00a0edit": "allow"}, {"read": {"": "deny"}},
        None, [], True, {"": "deny"}, {"edit": False}, {"read": " deny"},
        {"read": "asK"}, "accept", {"shell": {"*": "aſk"}},
    ):
        yield {"permission": policy}, None
        yield {"permission": "deny", "workspaces": {workspace: {"permission": policy}}}, None
        yield {"permission": policy, "workspaces": {workspace: {"permission": "ask"}}}, None
    for config in (
        {"Permission": "allow"}, {"permission": "deny", "PERMISSION": "allow"},
        {"PERMISSION_MODE": "yolo"}, {"permission_mode": "asK"},
        {"WORKSPACES": {workspace: {"permission": "allow", "permission_mode": "yolo"}}},
        {"permission": "deny", "workspaces": {workspace: {"Permission": "allow"}}},
        {"permission": "deny", "workspaces": {"elsewhere": {"permission": False}}},
    ):
        yield config, None


def inspect(binary, name, root, settings, mode):
    home = root / name
    home.mkdir(exist_ok=True)
    path = home / "settings.json"
    path.write_text(json.dumps(settings))
    before = path.read_bytes()
    env = {"PATH": os.environ["PATH"], "HOME": str(root), name.upper() + "_HOME": str(home)}
    if mode:
        env[name.upper() + "_PERMISSION_MODE"] = mode
    result = subprocess.run([binary, "permissions", "--json"], cwd=root, env=env,
                            capture_output=True, timeout=10, stdin=subprocess.DEVNULL)
    if path.read_bytes() != before:
        raise AssertionError(f"{name} changed settings during inspection")
    if result.returncode:
        if result.returncode != 1 or result.stdout or not result.stderr:
            raise AssertionError((settings, mode, result))
        return None  # gx includes the malformed field in its diagnostic.
    return json.loads(result.stdout)


if __name__ == "__main__":
    fx = Path(sys.argv[1]).resolve() / "zig-out/bin/fx"
    gx = Path(sys.argv[2]).resolve()
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp).resolve()
        for count, (settings, mode) in enumerate(scenarios(str(root)), 1):
            expected = inspect(fx, "fx", root, settings, mode)
            actual = inspect(gx, "gx", root, settings, mode)
            if expected != actual:
                raise AssertionError((settings, mode, expected, actual))
        print(f"Matched {count} permission configurations")
