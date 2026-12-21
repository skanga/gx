"""Compare configuration, launch flags and diagnostics with the local fx binary."""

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


def compare_status(fx, gx, root):
    cases = [
        {}, WORKSPACE, {"permission_mode": "full-access"}, {"max_agent_steps": 7},
        {"effort": "high", "fast_mode": True},
        dict(PROFILE, models={"codex": "fixture"}),
        {"provider": "grok", "models": {"grok": "fixture"}},
        {"provider": "google", "experimental": {"google": True}},
    ]

    def status(binary, name, settings):
        with tempfile.TemporaryDirectory() as directory:
            home = Path(directory).resolve() / "profile"
            home.mkdir()
            (home / "settings.json").write_text(json.dumps(settings))
            env = {"HOME": str(home.parent), "PATH": os.environ["PATH"], name.upper() + "_HOME": str(home)}
            result = subprocess.run([binary, "status", "--json"], env=env, cwd=root,
                                    text=True, capture_output=True, timeout=10)
            if result.returncode:
                raise RuntimeError((name, settings, result.stderr))
            data = json.loads(result.stdout)
            assert data.pop(name + "_home") == str(home)
            assert isinstance(data.pop("build_revision"), str)
            data["auth_help"] = data["auth_help"].replace("gx ", "fx ").replace("GX_", "FX_")
            for mode in data["modes"]:
                mode["description"] = mode["description"].replace("gx ", "fx ")
            return data

    for settings in cases:
        expected = status(fx, "fx", settings)
        actual = status(gx, "gx", settings)
        if expected != actual:
            raise AssertionError((settings, expected, actual))
    print(f"Matched {len(cases)} runtime status snapshots")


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


def config_result(output):
    data = json.loads(output.replace("$GX_HOME", "$FX_HOME"))
    if "error" in data:
        data["error"] = (data["error"].replace("gx ", "fx ")
                         .replace("a fx command", "an fx command").replace("GX_", "FX_")
                         .replace(".gx.", ".fx.").replace("for gx:", "for fx:"))
    return data


def schema_keys(doc):
    # gx shares nested settings through local references. Compare resolved
    # paths so changing an entire workspace subsection cannot go unnoticed.
    def walk(schema, prefix):
        if "$ref" in schema and schema["$ref"].startswith("#/"):
            path = schema["$ref"][2:].split("/")
            schema = doc
            for name in path:
                schema = schema[name]
        for key, value in schema.get("properties", {}).items():
            yield prefix + key
            yield from walk(value, prefix + key + ".")

    yield from walk(doc, "")
    yield from walk(doc.get("$defs", {}).get("workspace", {}), "workspace.")


def compare_commands(fx, gx, root):
    """Discover keys from fx and exercise both CLIs in disposable profiles."""
    def invoke(binary, name, args):
        env = {"PATH": os.environ["PATH"], "HOME": str(root), f"{name.upper()}_HOME": str(root / name)}
        return subprocess.run([binary, *args], cwd=root, env=env, capture_output=True,
                              timeout=10, text=True, stdin=subprocess.DEVNULL)

    clients = ((fx, "fx"), (gx, "gx"))
    for project in (True, False):
        args = ["config", "schema"] + (["--project"] if project else [])
        reference, port = [json.loads(invoke(*client, args).stdout) for client in clients]
        missing = set(schema_keys(reference)) - set(schema_keys(port))
        if missing:
            raise AssertionError((args, sorted(missing)))
        if reference["properties"].keys() != port["properties"].keys():
            raise AssertionError((args, reference["properties"].keys() ^ port["properties"].keys()))
    workspace = reference["$defs"]["workspace"]["properties"]
    if workspace.keys() != port["$defs"]["workspace"]["properties"].keys():
        raise AssertionError("workspace schema keys differ")
    props = reference["properties"]
    keys = list(props)
    keys.extend(f"{parent}.{key}" for parent, spec in props.items() for key in spec.get("properties", {}))
    keys.extend(f"tool_placement.{tool}" for tool in port["$defs"]["tool_placement"]["propertyNames"]["enum"])
    keys.extend(f"context_limits.{key}" for key in port["$defs"]["context_limits"]["properties"])
    keys.extend(["", "unknown", "models.codex", "tool_placement.unknown", "context_limits.unknown",
                 "models.chat", "models.gateway", "models.openai", "models.unknown", "models.a.b",
                 "permission.web_fetch", "experimental.mods", "shortcuts.ctrl+1", "shortcuts.alt+a",
                 "shortcuts.ctrl+q", "shortcuts.xxx"])
    values = dict(theme="light", effort="high", sandbox_team="team123", sandbox_project="project123",
                  update_channel="dev", auto_compact_percent="70", max_agent_steps="40",
                  max_tool_result_bytes="4096")
    count = 0
    for key in keys:
        value = values.get(key, "toolbox" if key.startswith("tool_placement.") else "true")
        for args in (["get", key], ["set", key, value], ["get", key, "--global"], ["unset", key]):
            results = []
            for client in clients:
                proc = invoke(*client, ["config", *args, "--json"])
                data = config_result(proc.stdout)
                results.append((proc.returncode, data))
            if results[0] != results[1]:
                raise AssertionError((args, results))
            count += 1
    print(f"Matched {count} configuration reads, writes and refusals")
    for option in ("--provider=codex", "--model=test", "--effort=high", "--ask", "--fast",
                   "--no-ultrafast", "--provider-order=a,b", "--no-provider-strict"):
        results = []
        for client in clients:
            proc = invoke(*client, [option, "config", "set", "fast_mode", "true", "--json"])
            results.append((proc.returncode, proc.stdout, proc.stderr.replace("gx", "fx")))
        if results[0] != results[1] or results[0][0] != 2:
            raise AssertionError((option, results))
    print("Matched rejection of agent flags before configuration changes")
    diagnostics = [
        ["--wat"], ["get"], ["get", ""], ["get", "fast_mdoe"],
        ["set", "fast_mode", "maybe"], ["set", "fast_mode", "true", "--workspace"],
        ["set", "fast_mode", "true", "--show-origin"], ["set", "permission_mode", "ask"],
        ["set", "providers", "{}"], ["unset", "sound"], ["unset", "status_line"],
    ]
    for args in diagnostics:
        results = []
        for client in clients:
            proc = invoke(*client, ["config", *args])
            results.append((proc.returncode, proc.stdout, proc.stderr.replace("gx", "fx").replace("$GX_HOME", "$FX_HOME")))
        if results[0] != results[1] or results[0][0] != 2:
            raise AssertionError((args, results))
    print(f"Matched {len(diagnostics)} configuration diagnostics")

    # Using help as the command exercises launch parsing without starting a
    # model request. The programs have their own help text and usage guides.
    options = ("context-limit", "tool-placement", "model", "provider", "provider-order",
               "effort", "permission-mode", "profile", "instances", "add-dir", "fast",
               "no-fast", "provider-strict", "ultrafast", "yolo", "ask", "auto",
               "full-access", "no-additional-dirs")
    values = ("", " ", "a", "a,b", "a,a", " aa ", "123", "0", "1", "-1", "+2", "01",
              "_a", "foo.bar", "x/y", "A", "full", "auto", "TRUE", "false", "true",
              "invalid!", "shell=toolbox", "skill_file_bytes=off", "--help")
    for option in options:
        for value in values:
            args = [f"--{option}={value}", "help"]
            results = []
            for client in clients:
                proc = invoke(*client, args)
                results.append((proc.returncode, proc.stderr.partition("\n")[0].replace("gx", "fx")))
            if results[0] != results[1]:
                raise AssertionError((args, results))
    print(f"Matched {len(options) * len(values)} launch flag cases")


def compare_shortcuts(fx, gx, root):
    cases = [
        ("get", "shortcuts.bad"), ("get", "shortcuts.bad", "--global"),
        ("unset", "shortcuts.bad"), ("unset", "shortcuts.bad"),
        ("set", "shortcuts.bad", "/fast"), ("set", "shortcuts.ctrl+c", "/fast"),
        ("set", "shortcuts.alt+m", "invalid"), ("set", "shortcuts.alt+m", "/quit"),
        ("set", "shortcuts.alt+m", '{"model":3}'), ("set", "shortcuts.alt+m", "{bad"),
        ("set", "shortcuts.Alt+Ctrl+K", "/model"), ("get", "shortcuts.ctrl+alt+k"),
        ("set", "shortcuts.ctrl+alt+k", "/fast"), ("unset", "shortcuts.Alt+Ctrl+K"),
        ("get", "shortcuts."), ("unset", "shortcuts."),
    ]
    def run(binary, name):
        home = root / name
        home.mkdir()
        path = home / "settings.json"
        path.write_text(json.dumps({"shortcuts": {"bad": "/help", "f8": "/fast"}}))
        env = {"HOME": str(root), "PATH": os.environ["PATH"], name.upper()+"_HOME": str(home)}
        for args in cases:
            proc = subprocess.run([binary, "config", *args, "--json"], cwd=root, env=env,
                                  capture_output=True, text=True, timeout=10, stdin=subprocess.DEVNULL)
            yield proc.returncode, config_result(proc.stdout), json.loads(path.read_text())

    for args, expected, actual in zip(cases, run(fx, "fx"), run(gx, "gx"), strict=True):
        if expected != actual:
            raise AssertionError((args, expected, actual))
    print(f"Matched {len(cases)} shortcut configuration cases")


if __name__ == "__main__":
    fx = Path(sys.argv[1]).resolve() / "zig-out/bin/fx"
    gx = Path(sys.argv[2]).resolve()
    for check in (compare_status, compare_shortcuts, compare_commands, compare):
        with tempfile.TemporaryDirectory() as directory:
            check(fx, gx, Path(directory).resolve())
