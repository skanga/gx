"""Compare legacy session imports using disposable copies of the fx fixtures.

Run python3 tests/integration/compare_legacy.py /path/to/fx dist/gx
after building both CLIs. The regular Go test suite does not require fx.
"""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile


def exercise(binary, source, ids, workspace, profile):
    shutil.copytree(source, profile)
    for path in profile.rglob("*"):
        path.chmod(0o700 if path.is_dir() else 0o600)
        if path.name == "events.jsonl":
            # The v1 catalog orders sessions by the later of metadata and log time.
            metadata = json.loads(path.with_name("session.json").read_bytes())
            timestamp = metadata["updated_at_ms"] * 1_000_000
            os.utime(path, ns=(timestamp, timestamp))

    def call(*args):
        result = subprocess.run(
            [binary, *args, "--json"], cwd=workspace, timeout=30,
            env={"PATH": os.environ["PATH"], "HOME": str(workspace),
                 "GX_HOME": str(profile), "FX_AUTO_UPGRADE": "0", "GX_AUTO_UPGRADE": "0"},
            capture_output=True,
        )
        if result.returncode and args[0] != "session":
            result.check_returncode()
        # Child IDs can be hidden from direct lookup after family conversion.
        return result.returncode, json.loads(result.stdout + result.stderr)

    def inspect(targets):
        return {"catalog": call("sessions", "--all"),
                **{key: call("session", key) for key in targets}}

    before = inspect(ids)
    report = call("sessions", "convert")
    # fx exposes named children only after converting their parent.
    if source.name == "family":
        ids = [*ids, ids[0] + "/helper", ids[0] + "/second"]
    after = inspect(ids)
    for key in ids:
        if "/" in key and after[key][0] != 0:
            raise AssertionError(f"missing child transcript {key}")
    return {"before": before, "conversion": {"report": report}, "after": after}



def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("fx_checkout", type=Path)
    parser.add_argument("gx_binary", type=Path)
    args = parser.parse_args()
    fx = args.fx_checkout.resolve()
    fixtures = fx / "tests/fixtures/v1-sessions"
    groups = json.loads((fixtures / "manifest.json").read_bytes())["kinds"]
    for name, ids in groups.items():
        with tempfile.TemporaryDirectory() as tmp:
            workspace = Path(tmp)
            expected = exercise(fx / "zig-out/bin/fx", fixtures / name, ids,
                                workspace, workspace / ".fx")
            actual = exercise(args.gx_binary.resolve(), fixtures / name, ids,
                              workspace, workspace / ".gx")
            for stage, reference in expected.items():
                for key in reference.keys() | actual[stage].keys():
                    if key not in reference or key not in actual[stage] or reference[key] != actual[stage][key]:
                        raise AssertionError(f"{name} {stage} {key} differs from fx")
            print(f"{name} passed")


if __name__ == "__main__":
    main()
