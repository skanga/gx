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


def client(binary, workspace, profile, *, allow_conversion_error=False):
    def call(*args):
        result = subprocess.run(
            [binary, *args, "--json"], cwd=workspace, timeout=30,
            env={"PATH": os.environ["PATH"], "HOME": str(workspace),
                 "GX_HOME": str(profile), "FX_AUTO_UPGRADE": "0", "GX_AUTO_UPGRADE": "0"},
            capture_output=True,
        )
        expected_failure = allow_conversion_error and args == ("sessions", "convert")
        if result.returncode and not expected_failure and (args[0] != "session" or args[1] == "fork"):
            result.check_returncode()
        # Child IDs can be hidden from direct lookup after family conversion.
        return result.returncode, json.loads(result.stdout + result.stderr)

    return call


def inspect(call, targets):
    return {"catalog": call("sessions", "--all"),
            **{key: call("session", key) for key in targets}}


def exercise(call, name, ids):
    # fx exposes named children only after converting their parent.
    if name == "family":
        ids = [*ids, ids[0] + "/helper", ids[0] + "/second"]
    before = inspect(call, ids)
    report = call("sessions", "convert")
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


def recover_legacy(binary, name, workspace, fixture, key):
    profile = workspace / ("." + name)
    prepare(fixture, profile)
    call = client(binary, workspace, profile)
    log = profile / "sessions" / key / "events.jsonl"
    original = log.read_bytes() if log.exists() else b""
    rules = log.with_name("permissions.json")
    saved = rules.read_bytes() if rules.exists() else None
    rules.write_bytes(b"invalid")
    dropped = recovery_copy(call, name, key)
    if not dropped[0].get("permission_rules_dropped") or rules.read_bytes() != b"invalid":
        raise AssertionError(f"{name} mishandled damaged permissions for {key}")
    if saved is None:
        rules.unlink()
    else:
        rules.write_bytes(saved)
    if log.exists() and log.read_bytes() != original:
        raise AssertionError(f"{name} changed source after dropping permissions for {key}")
    # A partial line is ignored on resume. Once newline-terminated, the
    # malformed frame requires recovery from the last validated boundary.
    damaged = original + b'{"schema_ver'
    log.write_bytes(damaged)
    status, problem = call("session", "recover", key)
    if status != 1 or problem.get("code") != "SessionRecoveryNotNeeded" or log.read_bytes() != damaged:
        raise AssertionError(f"{name} mishandled torn tail for {key}")
    damaged += b"\n"
    log.write_bytes(damaged)
    recovered = recovery_copy(call, name, key)
    if log.read_bytes() != damaged:
        raise AssertionError(f"{name} changed source log for {key}")
    return dropped, recovered


def recovery_copy(call, name, key):
    status, report = call("session", "recover", key)
    if status:
        if report.get("code") != "SessionRecoveryBoundaryInvalid":
            raise AssertionError(f"{name} unexpected recovery error for {key}")
        return report, None
    recovered = report.pop("recovered_id")
    status, detail = call("session", recovered)
    if status or recovered == key or detail.pop("id") != recovered:
        raise AssertionError(f"{name} invalid recovery copy for {key}")
    return report, detail


def check_writable_members(fx, gx, fixtures, groups):
    if os.name != "posix":
        return

    def source_state(folder):
        return {
            item.relative_to(folder): (item.stat().st_mode, item.read_bytes() if item.is_file() else None)
            for item in [folder, *folder.rglob("*")]
        }

    escaped_member = "subagent/bad\x1b[31m\x07img\n"
    for group, index, entry in (("side", 0, ""), ("side", 0, "events.jsonl"),
                                ("side", 0, escaped_member), ("family", 1, "")):
        with tempfile.TemporaryDirectory() as tmp:
            workspace = Path(tmp)
            root_id = groups[group][0]
            member = groups[group][index]
            results = []
            for binary, name in ((fx, "fx"), (gx, "gx")):
                home = workspace / ("." + name)
                prepare(fixtures / group, home)
                source = home / "sessions" / member
                if entry == escaped_member:
                    (source / entry).parent.mkdir(mode=0o700, exist_ok=True)
                    (source / entry).touch()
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


def check_pending_discovery(fx, gx):
    with tempfile.TemporaryDirectory() as tmp:
        workspace = Path(tmp)
        results = []
        for binary, name in ((fx, ".fx"), (gx, ".gx")):
            profile = workspace / name
            sessions = profile / "sessions"
            for key in ("pending-authority", "broken-backup", "stable-backup"):
                folder = sessions / key
                folder.mkdir(parents=True, mode=0o700)
                (folder / "authority.pending.json").write_text("pending")
                (folder / "events.jsonl").write_text("unidentified saved data\n")
                if key == "broken-backup":
                    (folder / "session.legacy.json").write_text("{")
                elif key == "stable-backup":
                    (folder / "session.legacy.json").write_text(json.dumps(dict(
                        schema_version=2, id=key, workspace_root=str(workspace),
                        conversation_language="en", created_at_ms=1, updated_at_ms=2,
                        history_len=1, history=[dict(user="question", assistant="answer")])))
            before = {p: p.read_bytes() for p in sessions.glob("*/*") if p.is_file()}
            call = client(binary, workspace, profile)
            results.append((call("sessions", "--all"), call("sessions", "convert")))
            if any(not path.exists() or path.read_bytes() != data for path, data in before.items()):
                raise AssertionError(f"{name} modified a pending upgrade")
        if results[0] != results[1]:
            raise AssertionError(results)
        print("pending upgrade discovery passed")


def check_conversion_errors(fx, gx):
    for case in ("invalid-turn", "pending", "pending-broken"):
        with tempfile.TemporaryDirectory() as tmp:
            workspace = Path(tmp)
            results = []
            for binary, name in ((fx, ".fx"), (gx, ".gx")):
                profile = workspace / name
                folder = profile / "sessions" / case
                folder.mkdir(parents=True, mode=0o700)
                if case.startswith("pending"):
                    (folder / "authority.pending.json").write_text("{}")
                raw = json.dumps(dict(schema_version=2, id=case, workspace_root=tmp,
                                      conversation_language="en", created_at_ms=1, updated_at_ms=2,
                                      history_len=1, history=[dict(user="question", assistant="answer")]))
                if case == "pending-broken":
                    raw = "{"
                path = folder / "session.json"
                path.write_text(raw)
                call = client(binary, workspace, profile, allow_conversion_error=True)
                status, result = call("sessions", "convert")
                if not status or result["unreadable"] != 1 or path.read_text() != raw:
                    raise AssertionError((name, case, result))
                results.append((status, result))
            if results[0] != results[1]:
                raise AssertionError(results)
    print("inline and pending conversion errors passed")


def check_dash_id(fx, gx, fixture, old_id):
    # fx session IDs use base64url. A single leading dash is part of the ID.
    key = "-_u88j00skyI"
    with tempfile.TemporaryDirectory() as tmp:
        workspace = Path(tmp)
        profile = workspace / ".fx"
        prepare(fixture, profile)
        folder = (profile / "sessions" / old_id).rename(profile / "sessions" / key)
        metadata = folder / "session.json"
        record = json.loads(metadata.read_bytes())
        record["id"] = key
        metadata.write_text(json.dumps(record))
        for marker in (profile / "continue").iterdir():
            marker.write_bytes(marker.read_bytes().replace(old_id.encode(), key.encode()))
        original = client(fx, workspace, profile)
        original("sessions", "convert")
        reference = inspect(original, [key])
        if reference[key][0] or reference[key][1]["id"] != key:
            raise AssertionError(reference[key])
        check_journals(workspace, gx, original, reference)
        print("single-dash session inspection, fork and recovery passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("fx_checkout", type=Path)
    parser.add_argument("gx_binary", type=Path)
    args = parser.parse_args()
    fx = args.fx_checkout.resolve()
    fixtures = fx / "tests/fixtures/v1-sessions"
    groups = json.loads((fixtures / "manifest.json").read_bytes())["kinds"]
    check_dash_id(fx / "zig-out/bin/fx", args.gx_binary.resolve(), fixtures / "cancelled", groups["cancelled"][0])
    check_pending_discovery(fx / "zig-out/bin/fx", args.gx_binary.resolve())
    check_conversion_errors(fx / "zig-out/bin/fx", args.gx_binary.resolve())
    check_writable_members(fx / "zig-out/bin/fx", args.gx_binary.resolve(), fixtures, groups)
    for name, ids in groups.items():
        with tempfile.TemporaryDirectory() as tmp:
            workspace = Path(tmp)
            expected = recover_legacy(fx / "zig-out/bin/fx", "fx", workspace, fixtures / name, ids[0])
            actual = recover_legacy(args.gx_binary.resolve(), "gx", workspace, fixtures / name, ids[0])
            if actual != expected:
                raise AssertionError(f"{name} legacy recovery differs from fx")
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
