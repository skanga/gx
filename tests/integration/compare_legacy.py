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


def prepare(source, profile):
    shutil.copytree(source, profile)
    for path in profile.rglob("*"):
        path.chmod(0o700 if path.is_dir() else 0o600)
        if path.name == "events.jsonl":
            # The v1 catalog orders sessions by the later of metadata and log time.
            metadata = json.loads(path.with_name("session.json").read_bytes())
            timestamp = metadata["updated_at_ms"] * 1_000_000
            os.utime(path, ns=(timestamp, timestamp))


def client(binary, workspace, profile):
    def call(*args):
        result = subprocess.run(
            [binary, *args, "--json"], cwd=workspace, timeout=30,
            env={"PATH": os.environ["PATH"], "HOME": str(workspace),
                 "GX_HOME": str(profile), "FX_AUTO_UPGRADE": "0", "GX_AUTO_UPGRADE": "0"},
            capture_output=True,
        )
        if result.returncode and (args[0] != "session" or args[1] == "fork"):
            result.check_returncode()
        # Child IDs can be hidden from direct lookup after family conversion.
        return result.returncode, json.loads(result.stdout + result.stderr)

    return call


def inspect(call, targets):
    return {"catalog": call("sessions", "--all"),
            **{key: call("session", key) for key in targets}}


def exercise(call, name, ids):
    before = inspect(call, ids)
    report = call("sessions", "convert")
    # fx exposes named children only after converting their parent.
    if name == "family":
        ids = [*ids, ids[0] + "/helper", ids[0] + "/second"]
    after = inspect(call, ids)
    for key in ids:
        if "/" in key and after[key][0] != 0:
            raise AssertionError(f"missing child transcript {key}")
    return {"before": before, "conversion": {"report": report}, "after": after}



def check_journals(workspace, gx_binary, fx, reference):
    # Copy before forking so gx starts with just the original fx journals.
    profile = workspace / "imported"
    shutil.copytree(workspace / ".fx", profile)
    gx = client(gx_binary, workspace, profile)
    targets = [key for key in reference if key != "catalog"]
    for key, actual in inspect(gx, targets).items():
        if actual != reference[key]:
            raise AssertionError(f"gx reading fx journal differs for {key}")

    for key in targets:
        if fx("session", key, "--tail", "1") != gx("session", key, "--tail", "1"):
            raise AssertionError(f"last turn differs for {key}")
        status, source = reference[key]
        if status or "/" in key:
            continue
        check_copy(fx, gx, key, source, "fork", "fork_id")
        if gx("session", key) != reference[key]:
            raise AssertionError(f"fork changed source {key}")

    # Damage disposable copies only after every intact family has been read.
    for key in targets:
        status, source = reference[key]
        if status or "/" in key:
            continue
        logs = [root / "sessions" / "v2" / key / "log.jsonl"
                for root in (workspace / ".fx", profile)]
        original = logs[0].read_bytes()
        # The v1 converter writes preferences after the transcript. A torn
        # first prefs record leaves no complete settings for inspection.
        lines = original.splitlines(keepends=True)
        index = next(i for i, line in enumerate(lines) if json.loads(line).get("key") == "prefs")
        partial = b"".join(lines[:index]) + lines[index][:-1]
        for log in logs:
            log.write_bytes(partial)
        for reader in (fx, gx):
            status, problem = reader("session", key)
            if status != 1 or problem.get("code") != "InvalidSessionFormat":
                raise AssertionError(f"accepted incomplete preferences for {key}")

        damaged = original + b"invalid record\n"
        for log in logs:
            log.write_bytes(damaged)
        for reader in (fx, gx):
            status, problem = reader("session", key)
            if status != 1 or problem.get("code") != "InvalidSessionFormat":
                raise AssertionError(f"accepted damaged final record for {key}")
        check_copy(fx, gx, key, source, "recover", "recovered_id")
        if any(log.read_bytes() != damaged for log in logs):
            raise AssertionError(f"recovery modified source journal {key}")


def check_copy(fx, gx, key, source, action, id_field):
    expected_status, expected = fx("session", action, key)
    status, actual = gx("session", action, key)
    if expected_status:
        if (action != "recover" or expected.get("code") != "SessionRecoveryBoundaryInvalid"
                or (status, actual) != (expected_status, expected)):
            raise AssertionError(f"unexpected {action} error for {key}")
        return
    copy_id = actual.pop(id_field)
    expected.pop(id_field)
    if status or actual != expected or copy_id == key:
        raise AssertionError(f"{action} report differs for {key}")

    # Compare to the original transcript independently of fx fork replay.
    status, copy = gx("session", copy_id)
    if status or copy["id"] != copy_id:
        raise AssertionError(f"cannot open gx {action} result for {key}")
    for field in ("history", "history_len", "conversation_language"):
        if copy[field] != source[field]:
            raise AssertionError(f"{action} of {key} changed {field}")


def check_writable_members(fx, gx, fixtures, groups):
    if os.name != "posix":
        return

    def source_state(folder):
        return {
            item.relative_to(folder): (item.stat().st_mode, item.read_bytes() if item.is_file() else None)
            for item in [folder, *folder.rglob("*")]
        }

    for group, index, entry in (("side", 0, ""), ("side", 0, "events.jsonl"), ("family", 1, "")):
        with tempfile.TemporaryDirectory() as tmp:
            workspace = Path(tmp)
            root_id = groups[group][0]
            member = groups[group][index]
            results = []
            for binary, name in ((fx, "fx"), (gx, "gx")):
                home = workspace / ("." + name)
                prepare(fixtures / group, home)
                source = home / "sessions" / member
                (source / entry).chmod(0o646 if entry else 0o757)
                before = source_state(source)
                refused = []
                commands = [("session", "recover", root_id), ("sessions", "convert"),
                            ("ask", "--resume", root_id, "continue")]
                if not index:
                    commands.append(("session", root_id))
                for args in commands:
                    run = subprocess.run(
                        [binary, *args, "--json"], cwd=workspace, timeout=10, capture_output=True,
                        env={"PATH": os.environ["PATH"], "HOME": str(workspace), "GX_HOME": str(home),
                             "GX_PROVIDER": "chat", "GX_MODEL": "fixture", "GX_API_KEY": "fixture",
                             "GX_BASE_URL": "http://127.0.0.1:1", "FX_AUTO_UPGRADE": "0"},
                    )
                    if run.returncode != 1:
                        raise AssertionError((name, args, run.returncode))
                    report = json.loads(run.stdout)
                    if args[0] == "sessions":
                        if report["converted"] or report["unreadable"] != index + 1:
                            raise AssertionError(report)
                        message = next(row["reason"] for row in report["skipped"] if row["id"] == root_id)
                    elif args[0] == "ask":
                        if report["error"] != "InvalidSessionFormat":
                            raise AssertionError(report)
                        message = run.stderr.decode().strip()
                    else:
                        if report["code"] != "DurablePathUnsafe":
                            raise AssertionError(report)
                        message = report["error"]
                    if "others can write" not in message or member not in message:
                        raise AssertionError(message)
                    refused.append(message.replace("~/.fx", '"$GX_HOME"').replace("fx ", "gx "))
                    if source_state(source) != before:
                        raise AssertionError((name, args, "modified writable session"))
                results.append(refused)
            if results[0] != results[1]:
                raise AssertionError((group, entry, results))
    print("writable legacy members passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("fx_checkout", type=Path)
    parser.add_argument("gx_binary", type=Path)
    args = parser.parse_args()
    fx = args.fx_checkout.resolve()
    fixtures = fx / "tests/fixtures/v1-sessions"
    groups = json.loads((fixtures / "manifest.json").read_bytes())["kinds"]
    check_writable_members(fx / "zig-out/bin/fx", args.gx_binary.resolve(), fixtures, groups)
    for name, ids in groups.items():
        with tempfile.TemporaryDirectory() as tmp:
            workspace = Path(tmp)
            prepare(fixtures / name, workspace / ".fx")
            prepare(fixtures / name, workspace / ".gx")
            original = client(fx / "zig-out/bin/fx", workspace, workspace / ".fx")
            port = client(args.gx_binary.resolve(), workspace, workspace / ".gx")
            expected = exercise(original, name, ids)
            actual = exercise(port, name, ids)
            for stage, reference in expected.items():
                for key in reference.keys() | actual[stage].keys():
                    if key not in reference or key not in actual[stage] or reference[key] != actual[stage][key]:
                        raise AssertionError(f"{name} {stage} {key} differs from fx")
            check_journals(workspace, args.gx_binary.resolve(), original, expected["after"])
            print(f"{name} passed")


if __name__ == "__main__":
    main()
