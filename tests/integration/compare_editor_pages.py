"""Run python3 tests/integration/compare_editor_pages.py ./fx ./dist/gx on Linux."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

from compare_legacy import prepare


def pages(binary, workspace, cwd):
    def request(number, method, **params):
        return json.dumps(dict(jsonrpc="2.0", id=number, method=method, params=params))

    def read(cursor=None):
        params = {} if cwd is None else {"cwd": str(cwd)}
        if cursor is not None:
            params["cursor"] = cursor
        lines = [request(1, "initialize", protocolVersion=1),
                 request(2, "session/list", **params)]
        result = subprocess.run(
            [binary, "acp"], cwd=workspace, timeout=15, capture_output=True,
            input="\n".join(lines) + "\n", text=True, check=True,
            env={"PATH": os.environ["PATH"], "HOME": str(workspace),
                 "GX_HOME": str(workspace / ".gx"), "AI_GATEWAY_API_KEY": "fixture"},
        )
        replies = [json.loads(line) for line in result.stdout.splitlines()]
        return next(reply for reply in replies if reply.get("id") == 2)["result"]

    first = read()
    # A cursor must also work after the editor reconnects.
    return first, read(first["nextCursor"])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("fx", type=Path)
    parser.add_argument("gx", type=Path)
    args = parser.parse_args()
    fx = args.fx.resolve()
    fixtures = fx / "tests/fixtures/v1-sessions"
    key = json.loads((fixtures / "manifest.json").read_bytes())["kinds"]["plain"][0]
    with tempfile.TemporaryDirectory() as tmp:
        workspace = Path(tmp)
        other = workspace / "other"
        other.mkdir()
        seed = workspace / "seed"
        prepare(fixtures / "plain", seed)
        sessions = workspace / ".fx" / "sessions"
        ids = [f"Page{i:08d}" for i in range(105)]
        for i, name in enumerate(ids):
            dest = sessions / name
            shutil.copytree(seed / "sessions" / key, dest)
            header = dest / "session.json"
            meta = json.loads(header.read_bytes())
            meta.update(id=name, workspace_root=str(other if i == 2 else workspace))
            header.write_text(json.dumps(meta))
        shutil.copytree(workspace / ".fx", workspace / ".gx")
        for cwd in (None, workspace):
            expected = pages(fx / "zig-out/bin/fx", workspace, cwd)
            actual = pages(args.gx.resolve(), workspace, cwd)
            if actual != expected:
                raise AssertionError(f"editor pages differ for {cwd}")
            first, last = actual
            listed = [row["sessionId"] for page in actual for row in page["sessions"]]
            wanted = [key for key in reversed(ids) if cwd is None or key != ids[2]]
            if len(first["sessions"]) != 100 or "nextCursor" in last or listed != wanted:
                raise AssertionError(f"wrong order, page size or membership for {cwd}")
            print(f"Matched {len(listed)} sessions across two pages")


if __name__ == "__main__":
    main()
