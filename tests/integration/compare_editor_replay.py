"""Compare ACP session/load updates with a local fx build and its saved fixtures."""
import argparse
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
    result = subprocess.run(
        [binary, "acp"], cwd=workspace, timeout=15, capture_output=True,
        input="\n".join(lines) + "\n", text=True, check=True,
        env={"PATH": os.environ["PATH"], "HOME": str(workspace),
             "GX_HOME": str(profile), "AI_GATEWAY_API_KEY": "fixture"},
    )
    replies = set()
    updates = []
    ids = {}
    for line in result.stdout.splitlines():
        packet = json.loads(line)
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
            if actual != expected:
                raise AssertionError(f"{name} session/load updates differ from fx")
            print(f"{name} matched {len(actual)} updates")


if __name__ == "__main__":
    main()
