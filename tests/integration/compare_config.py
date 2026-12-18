"""Compare scoped configuration snapshots with the local fx binary."""

import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


PROJECT = dict(provider_strict=True, max_agent_steps=32, max_tool_result_bytes=2222, context=True)
PROFILE = dict(
    provider_strict=False, effort="high", fast_mode=False, theme="light", provider="codex",
    auto_compact_percent=74, max_agent_steps=24, max_tool_result_bytes=2345, context=False,
    permission_mode="ask", status_line=dict(workspace=False, session=True),
    sound=dict(max=True, turn_end=False), experimental=dict(hooks=True),
    prompt_history=dict(enabled=False), ultrafast_mode=True,
)
WORKSPACE = dict(
    provider_strict=True, effort="low", fast_mode=True, auto_compact_percent=65,
    max_agent_steps=30, max_tool_result_bytes=3456, context=True, permission_mode="auto",
    status_line=dict(context=False, session=False), sound=dict(max=False),
    experimental=dict(hooks=False), prompt_history=dict(enabled=True),
)
OVERRIDES = dict(
    MODEL=" gpt-test ", ULTRAFAST="off", AUTO_COMPACT_PERCENT="50", AUTO_UPGRADE="false",
    REVIEW_MODEL="review", PROVIDER_ORDER="a,b", PROVIDER_STRICT="true", THEME="light",
    SOUND="off", MAX_AGENT_STEPS="5", PROVIDER="codex", PERMISSION_MODE="ask",
)


def snapshot(binary, name, root, args, overrides):
    env = {"HOME": str(root), "PATH": os.environ["PATH"]}
    for key, value in dict(overrides, HOME=str(root / name)).items():
        env[f"{name.upper()}_{key}"] = value
    result = subprocess.run(
        [binary, "config", *args, "--json"], cwd=root, env=env,
        capture_output=True, text=True, timeout=10,
    )
    data = json.loads(result.stdout)
    if result.returncode:
        if data.get("code") != "ConfigKeyNotSet":
            raise RuntimeError((name, args, data, result.stderr))
        return data["code"]
    for entry in data["entries"]:
        if entry.get("file") == f".{name}.json":
            entry["file"] = ".fx.json"
        for field in ("variable", "file"):
            if field in entry:
                entry[field] = entry[field].replace("GX_", "FX_")
    return data


def compare(fx, gx, root):
    for name in ("fx", "gx"):
        home = root / name
        home.mkdir()
        settings = dict(PROFILE, workspaces={str(root): WORKSPACE})
        (home / "settings.json").write_text(json.dumps(settings))
        (root / f".{name}.json").write_text(json.dumps(PROJECT))
    count = 0
    for overrides in (
        {}, {"PROVIDER": "grok"}, {"PROVIDER": "google"}, {"PROVIDER": "missing"},
        {"MODEL": "gpt-test"}, OVERRIDES,
    ):
        for scope in ([], ["--global"], ["--workspace"]):
            for key in ("", *PROFILE, "experimental.monitor", "sound.attention_required", "cache_warming"):
                args = (["get", key] if key else ["list"]) + scope
                expected = snapshot(fx, "fx", root, args, overrides)
                actual = snapshot(gx, "gx", root, args, overrides)
                if expected != actual:
                    raise AssertionError((args, overrides, expected, actual))
                count += 1
    print(f"Matched {count} configuration snapshots")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as directory:
        compare(Path(sys.argv[1]).resolve() / "zig-out/bin/fx",
                Path(sys.argv[2]).resolve(), Path(directory).resolve())
