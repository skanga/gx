"""Compare MCP inventory, configuration warnings, and edit limits with local fx."""

import json
from pathlib import Path
import subprocess
import sys
import tempfile


def check(binary, name, root):
    home = root / ("." + name)
    home.mkdir()
    profile = home / "mcp.json"
    project = root / ".mcp.json"

    def run(*args):
        return subprocess.run(
            [binary, "mcp", *args], cwd=root, capture_output=True, text=True,
            env={"HOME": str(root), "GX_HOME": str(home)}, timeout=15,
        )

    def inventory():
        result = run("list", "--json")
        result.check_returncode()
        rows = json.loads(result.stdout)["servers"]
        notes = result.stderr.replace("~/.fx", "$GX_HOME").replace("fx ", "gx ")
        return [(row["name"], row["status"]) for row in rows], notes

    servers = {key: {"command": "unused"} for key in (
        "two words", "it's here", "evil\x1b]0;title\x07", "hidden\u202e", "a\x80b",
    )}
    project.write_text(json.dumps({"mcpServers": servers}))
    snapshots = []
    for keys in (
        ("mcp", "mcpServers", "mcp_servers"), ("mcp_servers", "mcp", "mcpServers"),
        ("mcpServers", "mcp"), ("mcp", "mcpServers"), ("servers", "mcp_servers"), (),
    ):
        profile.write_text(json.dumps({key: {key: {"command": "unused"}} for key in keys}))
        snapshots.append(inventory())

    for levels in (63, 64, 256, 300, 400_000):
        for flag, path, server in (("--global", profile, "old"), ("--project", project, "proj")):
            nested = "[" * levels + "]" * levels
            original = ('{"mcpServers":{"' + server + '":{"command":"true"}},"notes":' + nested + '}').encode()
            path.write_bytes(original)
            for args in (("add", flag, "web", "--", "true"), ("remove", flag, server)):
                result = run(*args)
                if levels == 63:
                    result.check_returncode()
                elif (result.returncode == 0 or "nested more than 64 levels" not in result.stderr
                      or path.read_bytes() != original):
                    raise AssertionError((name, levels, args, result))
            if levels == 63:
                path.write_bytes(original)
        rows, notes = inventory()
        if sorted(key for key, _ in rows) != ["old", "proj"] or notes:
            raise AssertionError((name, levels, rows, notes))
        snapshots.append((rows, notes))
    return snapshots


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as ref, tempfile.TemporaryDirectory() as port:
        expected = check(Path(sys.argv[1]).resolve() / "zig-out/bin/fx", "fx", Path(ref))
        actual = check(Path(sys.argv[2]).resolve(), "gx", Path(port))
        for index, (left, right) in enumerate(zip(expected, actual, strict=True)):
            if left != right:
                raise AssertionError((index, left, right))
        print(f"Matched {len(actual)} MCP configuration scenarios")
