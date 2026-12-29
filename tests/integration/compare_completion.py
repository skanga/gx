"""Compare Bash Tab candidates from the local fx and gx executables."""

import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import tempfile


def cases(reference):
    # The pinned fx script has one case arm per command path. Include nested
    # commands even when they share all of their flags with their parent.
    paths = set(re.findall(r"^ + '([a-z ]*)'\) echo '--", reference, re.M))
    if not {"", "ask", "mcp add", "sessions ls", "config get"} <= paths:
        raise AssertionError("fx completion command table changed")
    for path in sorted(paths):
        for suffix in (("",), ("-",), ("--",), ("--json", "--"), ("--help", "--")):
            yield [*path.split(), *suffix]
    for command in ("", "ask", "acp", "pr", "issue"):
        for flag in ("--provider", "--permission-mode", "--effort"):
            yield [*command.split(), flag, ""]
    for words in (["-r", ""], ["--resume", ""], ["usage", "--period", ""], ["upgrade", "--channel", ""],
                  ["config", "get", "status_line.c"], ["config", "get", "models."],
                  ["--model", "fixture", "ask", "--permission-m"]):
        yield words


def complete(script, name, probes, env):
    # Invoke the registered function with Bash's real word array. Preserve the
    # final empty word after a space and keep dollar-prefixed keys literal.
    lines = [script, f'fn=$(complete -p {name} | sed -n "s/.*-F \\([^ ]*\\).*/\\1/p")', 'test -n "$fn" || exit 1']
    for words in probes:
        lines.extend([f"COMP_WORDS=({name} {shlex.join(words)})", f"COMP_CWORD={len(words)}",
                      'COMPREPLY=()', '"$fn"', '''printf '%s\\n' "${COMPREPLY[*]}"'''])
    output = subprocess.run(["bash", "--noprofile", "--norc"], input="\n".join(lines),
                            env=env, text=True, capture_output=True, check=True, timeout=60)
    if output.stderr:
        raise AssertionError(output.stderr)
    return [set(line.split()) for line in output.stdout.splitlines()]


def main(fx, gx):
    with tempfile.TemporaryDirectory() as home:
        env = {"PATH": os.environ["PATH"], "HOME": home, "LC_ALL": "C"}
        scripts = [subprocess.check_output([binary, "completion", "bash"], env=env, text=True, timeout=10)
                   for binary in (fx / "zig-out/bin/fx", gx)]
        probes = list(cases(scripts[0]))
        expected = complete(scripts[0], "fx", probes, env)
        actual = complete(scripts[1], "gx", probes, env)
        for words, want, got in zip(probes, expected, actual, strict=True):
            if want - got:
                raise AssertionError((words, sorted(want - got)))
        if list(Path(home).iterdir()):
            raise AssertionError("completion modified the isolated home")
        print(f"Matched fx candidates for {len(probes)} Bash completion cases")

        # Compare both directions so a disabled experiment cannot leak commands.
        profile = Path(home) / "profile"
        profile.mkdir()
        env.update(FX_HOME=str(profile), GX_HOME=str(profile))
        probes = [["mod"], ["mod", ""], ["mods", ""]]
        for enabled in ("false", "true"):
            (profile / "settings.json").write_text('{"experimental":{"mods":' + enabled + '}}')
            results = []
            for binary, name in ((fx / "zig-out/bin/fx", "fx"), (gx, "gx")):
                script = subprocess.check_output([binary, "completion", "bash"], env=env, text=True, timeout=10)
                results.append(complete(script, name, probes, env))
            if results[0] != results[1]:
                raise AssertionError((enabled, results))
        print("Matched exact mod candidates with experimental.mods off and on")


if __name__ == "__main__":
    main(Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve())
