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

    endpoint = "https://x.example/mcp"
    urls = [
        "http://example.com/mcp", "http://localhost.:8080/mcp", "http://127.0.0.2/mcp",
        "https://[::1]evil.test/mcp", "https://[]/mcp", "https://[::1]:foo]/mcp",
        "https://[::1]::1]/mcp", "https://user:secret@x.example/mcp", endpoint + "#part",
        "https:///mcp", endpoint + " space", endpoint + "\r\nX-Bad:1",
    ]
    cases = [["web", url] for url in urls]
    cases.extend([
        ["web", endpoint, "--header", "Host=a"],
        ["web", endpoint, "--header", "X-A=1", "--header", "x-a=2"],
        ["web", endpoint, "--header", "Bad Header=1"],
        ["web", endpoint, "--header", "X-K=${"],
        ["web", endpoint, "--header", "X-K=${1X}"],
    ])
    for flag, path in (("--global", profile), ("--project", project)):
        original = b'{"mcpServers":{"old":{"command":"true"}}}'
        path.write_bytes(original)
        commands = [["--no-login", *args] for args in cases]
        if flag == "--global":
            commands.append(["--no-login", "web", endpoint, "--header", "Authorization=Bearer secret"])
        commands.append(["--env", "K=${", "web", "--", "node", "server.js"])
        for args in commands:
            result = run("add", flag, *args)
            if (result.returncode != 1 or result.stdout or "secret" in result.stderr
                    or not result.stderr or path.read_bytes() != original):
                raise AssertionError((name, flag, args, result))
            snapshots.append(result.stderr.replace("~/.fx", "$GX_HOME").replace("fx ", "gx "))

    project.write_text("{}")
    bad = {str(i): {"type": "http", "url": url} for i, url in enumerate([*urls, "ftp://x.example"])}
    bad.update({
        "reserved": {"type": "http", "url": endpoint, "headers": {"Host": "bad"}},
        "later": {"type": "http", "url": endpoint, "headers": {"X-Key": "${GX_TEST_UNSET}"}},
        "literal": {"command": "unused", "args": ["$${GX_TEST_UNSET}"]},
        "fallback": {"command": "unused", "args": ["${GX_TEST_UNSET:-}"]},
        "malformed": {"command": "unused", "env": {"X": "${"}},
    })
    profile.write_text(json.dumps({"mcpServers": bad}))
    snapshots.append(inventory())

    # Inspect endpoint and header handling without starting any server.
    for url in ("https://host:0", "https://host:65536", "https://host:", "https://host:0123",
                "HTTPS://host", "http://LOCALHOST", "http://localhost:0", "https://[::1]",
                "https://[::ffff:127.0.0.1]", "https://é.com", "https://x?q=%2f",
                "http://127.0.0.1:8080", "https://a_b", "https://x?test=foo#", "http://[::1]:8111"):
        profile.write_text(json.dumps({"mcpServers": {"test": {"type": "http", "url": url}}}))
        snapshots.append(inventory())
    for header in ("Connection", "Cookie", "User-Agent", "Authorization", "X-API-Key",
                   "Content-Length", "Mcp-Session-Id", "Mcp-Protocol-Version", "Proxy-Authorization",
                   "Accept", "Content-Type", "Origin", "Forwarded", "Transfer-Encoding",
                   "X-Forwarded-For", "TE", "Upgrade"):
        config = {"type": "http", "url": endpoint, "headers": {header: "fixture"}}
        profile.write_text(json.dumps({"mcpServers": {"test": config}}))
        snapshots.append(inventory())

    # Profile entries expand even when disabled. A project entry waits
    # for admission before resolving any references.
    entry = {"command": "unused", "args": ["${GX_TEST_UNSET}"]}
    profile.write_text(json.dumps({"mcp": {"off": dict(entry, enabled=False)}}))
    project.write_text(json.dumps({"mcpServers": {"pending": entry}}))
    snapshots.append(inventory())
    run("approve", "pending").check_returncode()
    snapshots.append(inventory())

    profile.write_text('{"mcp":{},"mcpServers":{}}')
    result = run("add", "web", "--", "true")
    if result.returncode != 1 or profile.read_text() != '{"mcp":{},"mcpServers":{}}':
        raise AssertionError(result)
    snapshots.append(result.stderr.replace("~/.fx", "$GX_HOME"))

    # Ignored options are runtime notes, not errors in status or doctor.
    policy = {
        "stdio": dict(command="true", required=True, restart_limit=0, enabled=False),
        "remote": dict(type="http", url=endpoint, required=True, restart_limit=999, enabled=False),
        "defaults": dict(command="true", restart_limit=1, enabled=False),
    }
    project.write_text(json.dumps({"mcpServers": {"project": dict(command="true", required=True, restart_limit=2)}}))
    for key, values in {
        "startup_timeout_ms": [None, 0, -1, 1, 2**32 - 1, 2**32, 1.5, "1000"],
        "operation_timeout_ms": [None, 0, 1, 2**32 - 1, 2**32],
        "restart_limit": [None, -1, 1, 255, 256],
        "required": [None, 1, "true"],
        "enabled": [None, 0, "false"],
        "shared": [None, 1, "true"],
    }.items():
        for i, value in enumerate(values):
            policy[f"{key}_{i}"] = {"command": "true", "enabled": False, key: value}
    profile.write_text(json.dumps({"mcp": policy}))
    snapshots.append(inventory())
    for verb in ("status", "doctor"):
        result = subprocess.run(
            [binary, verb, "--json"], cwd=root, capture_output=True, text=True,
            env={"HOME": str(root), "GX_HOME": str(home), "PATH": "/usr/bin:/bin"}, timeout=15,
        )
        health = json.loads(result.stdout)["mcp"]
        snapshots.append((
            [(item["name"], item["required"], item["connection"]) for item in health["servers"]],
            [issue.replace("~/.fx", "$GX_HOME") for issue in health["configuration_issues"]],
        ))

    project.write_text("{}")
    malformed = [
        None, [], {"command": ["x", None]}, {"command": "x", "args": [1]},
        {"command": "x", "env": {"K": None}}, {"command": "x", "environment": 1},
        {"command": "x", "environment": {"K": "good"}, "env": {"K": "${MISSING}"}},
        {"command": ["x", "a"], "args": 1}, {"command": "x", "headers": 1},
        {"type": "http", "url": endpoint, "args": 1},
        {"type": "http", "url": endpoint, "headers": {"X": None}},
        {"type": "http", "url": endpoint, "header_env": {"X": "BAD NAME"}},
        {"type": "http", "url": endpoint, "bearer_token_env": "1BAD"},
    ]
    profile.write_text(json.dumps({"mcpServers": dict(enumerate(malformed))}))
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
    if Path("/bin/sh").exists():
        project.write_text("{}")
        for shared in (False, True):
            for script, expected in (
                ("echo one >&2; echo two >&2; echo three >&2; echo four >&2; exit 7", "exited with code 7"),
                ("echo 'Server started on stdio'; while read -r line; do :; done", "Server started on stdio"),
            ):
                server = dict(command=["/bin/sh", "-c", script], shared=shared, startup_timeout_ms=500)
                profile.write_text(json.dumps({"mcp": {"local": server}}))
                result = run("show", "local", "--json")
                details = json.loads(result.stdout)
                if result.returncode != 1 or details["status"] != "retrying" or expected not in details["error"]:
                    raise AssertionError((name, shared, details))
                snapshots.append(details["error"].replace("fx's", "gx's"))

    return snapshots


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as ref, tempfile.TemporaryDirectory() as port:
        expected = check(Path(sys.argv[1]).resolve() / "zig-out/bin/fx", "fx", Path(ref))
        actual = check(Path(sys.argv[2]).resolve(), "gx", Path(port))
        for index, (left, right) in enumerate(zip(expected, actual, strict=True)):
            if left != right:
                raise AssertionError((index, left, right))
        print(f"Matched {len(actual)} MCP configuration scenarios")
