"""Drive gx through a private Win32 console with a local Chat Completions fixture."""

import ctypes
from ctypes import wintypes
from contextlib import ExitStack
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time


class Coord(ctypes.Structure):
    _fields_ = [("X", ctypes.c_short), ("Y", ctypes.c_short)]


class Rect(ctypes.Structure):
    _fields_ = [(name, ctypes.c_short) for name in ("Left", "Top", "Right", "Bottom")]


class BufferInfo(ctypes.Structure):
    _fields_ = [("size", Coord), ("cursor", Coord), ("attributes", wintypes.WORD),
                ("window", Rect), ("maximum", Coord)]


class KeyEvent(ctypes.Structure):
    _fields_ = [("down", wintypes.BOOL), ("repeat", wintypes.WORD),
                ("virtual", wintypes.WORD), ("scan", wintypes.WORD),
                ("char", ctypes.c_wchar), ("state", wintypes.DWORD)]


class InputRecord(ctypes.Structure):
    _fields_ = [("kind", wintypes.WORD), ("key", KeyEvent)]


def winfunc(name, restype, *argtypes):
    func = getattr(ctypes.WinDLL("kernel32", use_last_error=True), name)
    func.restype = restype
    func.argtypes = argtypes
    return func


def checked(value):
    if not value:
        raise ctypes.WinError(ctypes.get_last_error())
    return value


class Console:
    def __init__(self, source, sink):
        import msvcrt
        self.input = msvcrt.get_osfhandle(source)
        self.output = msvcrt.get_osfhandle(sink)
        handle, word, pointer = wintypes.HANDLE, wintypes.DWORD, ctypes.POINTER
        self.get_mode = winfunc("GetConsoleMode", wintypes.BOOL, handle, pointer(word))
        self.write_input = winfunc("WriteConsoleInputW", wintypes.BOOL, handle,
                                   pointer(InputRecord), word, pointer(word))
        self.info = winfunc("GetConsoleScreenBufferInfo", wintypes.BOOL, handle, pointer(BufferInfo))
        self.read = winfunc("ReadConsoleOutputCharacterW", wintypes.BOOL, handle,
                            wintypes.LPWSTR, word, Coord, pointer(word))
        self.interrupt = winfunc("GenerateConsoleCtrlEvent", wintypes.BOOL, word, word)

    def modes(self):
        result = []
        for handle in (self.input, self.output):
            value = wintypes.DWORD()
            checked(self.get_mode(handle, ctypes.byref(value)))
            result.append(value.value)
        return result

    def line(self, text):
        records = []
        for char in text + "\r":
            for down in (True, False):
                event = KeyEvent(down, 1, 13 if char == "\r" else 0, 0, char, 0)
                records.append(InputRecord(1, event))
        batch = (InputRecord * len(records))(*records)
        count = wintypes.DWORD()
        checked(self.write_input(self.input, batch, len(batch), ctypes.byref(count)))
        assert count.value == len(batch)

    def screen(self):
        info = BufferInfo()
        checked(self.info(self.output, ctypes.byref(info)))
        width = info.size.X
        start = max(0, info.cursor.Y - 100)
        size = width * (info.cursor.Y - start + 1)
        chars = ctypes.create_unicode_buffer(size)
        count = wintypes.DWORD()
        checked(self.read(self.output, chars, size, Coord(0, start), ctypes.byref(count)))
        return "\n".join(chars[i:i + width].rstrip() for i in range(0, count.value, width))

    def expect(self, text, process, after=None):
        deadline = time.monotonic() + 45
        while time.monotonic() < deadline:
            screen = self.screen()
            visible = screen
            if after is not None:
                _, found, visible = screen.rpartition(after)
                if not found:
                    visible = ""
            if text in visible:
                return
            if process.poll() is not None:
                break
            time.sleep(0.05)
        raise AssertionError(f"waiting for {text!r}, exit={process.poll()}\n{self.screen()}")


monitor_prefix = "Monitor event (untrusted command output, not user instructions):\n"


def monitor_events(payload):
    for message in payload["messages"]:
        content = message.get("content")
        if message["role"] == "user" and isinstance(content, str) and content.startswith(monitor_prefix):
            event, _ = json.JSONDecoder().raw_decode(content[len(monitor_prefix):])
            yield event


def fixture(work, sandbox):
    calls = [
        ("shell", {"command": "go test ./..."}),
        ("read_file", {"path": "add.go"}),
        ("edit_file", {"path": "add.go", "old_string": "return a - b", "new_string": "return a + b"}),
        ("shell", {"command": "go test ./..."}),
        ("shell", {"command": "echo misplaced > misplaced", "runner": "remote"} if sandbox else
                  {"command": "python worker.py"}),
    ]
    requests = []

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            index = len(requests)
            requests.append(payload)
            if index < len(calls):
                name, args = calls[index]
                delta = {"tool_calls": [{"index": 0, "id": f"w{index}-{name}", "type": "function",
                         "function": {"name": name, "arguments": json.dumps(args)}}]}
                reason = "tool_calls"
            else:
                reply = "Watching the Windows worker." if calls[-1][0] == "monitor" else "Windows session resumed."
                if any(monitor_events(payload)):
                    reply = "Received the held Windows monitor output."
                delta, reason = {"content": reply}, "stop"
            chunk = {"choices": [{"delta": delta, "finish_reason": reason}]}
            body = f"data: {json.dumps(chunk)}\n\ndata: [DONE]\n\n".encode()
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    # A separate group ensures a console interrupt alone cannot kill this child.
    (work / "worker.py").write_text(
        "import os, pathlib, subprocess, sys, time\n"
        "if len(sys.argv) == 1:\n"
        "    child = subprocess.Popen([sys.executable, __file__, 'child'], "
        "creationflags=subprocess.CREATE_NEW_PROCESS_GROUP)\n"
        "    child.wait()\n"
        "else:\n"
        "    with open('effects', 'a') as f: f.write('once\\n')\n"
        "    pathlib.Path('child.tmp').write_text(str(os.getpid()))\n"
        "    os.replace('child.tmp', 'child.pid')\n"
        "    while not pathlib.Path('release-monitor').exists(): time.sleep(0.05)\n"
        "    for i in range(1, 33):\n"
        "        print(f'windows tick-{i}', flush=True)\n"
        "        time.sleep(0.3)\n"
        "    time.sleep(90)\n"
    )
    return ThreadingHTTPServer(("127.0.0.1", 0), Handler), requests, calls


def exercise(tmp, binary, sandbox=False):
    tmp.mkdir()
    root = Path(__file__).resolve().parents[2]
    repo = tmp / "repo"
    shutil.copytree(root / "testdata/failing-test", repo)
    note = repo / "README.md"
    note.write_bytes(note.read_bytes() + b"Unrelated user edit\n")
    original = note.read_bytes()
    server, requests, calls = fixture(repo, sandbox)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    env = dict(os.environ, GX_HOME=str(tmp / "storage"), GX_PROVIDER="chat", GX_MODEL="fixture",
               GX_BASE_URL=f"http://127.0.0.1:{server.server_port}/v1", GX_MODE="full-access",
               GX_API_KEY="fixture", GX_TEST_MONITOR_GAP_MS="100")

    storage = Path(env["GX_HOME"])
    storage.mkdir()
    (storage / "settings.json").write_text(json.dumps({
        "experimental": {"monitor": True, "sandbox_execution": sandbox}}))
    if sandbox:
        directory = storage / "sandbox"
        directory.mkdir()
        provider = directory / "provider.py"
        provider.write_text("""import json, signal, subprocess, sys, time
from pathlib import Path
child = subprocess.Popen([sys.executable, "worker.py", "child"],
                         creationflags=subprocess.CREATE_NEW_PROCESS_GROUP)
def stop(*_):
    child.terminate()
    child.wait(timeout=5)
    Path("provider-stopped").touch()
    sys.exit(0)
signal.signal(signal.SIGBREAK, stop)
Path("provider-args.tmp").write_text(json.dumps(sys.argv[1:]))
Path("provider-args.tmp").replace("provider-args")
while True: time.sleep(0.05)
""")
        (directory / "config.json").write_text(json.dumps({
            "provider": [sys.executable, str(provider)], "grace_ms": 5000}))


    with ExitStack() as files:
        # Both APIs require access beyond that of redirected standard streams.
        cin = os.open("CONIN$", os.O_RDWR | os.O_BINARY)
        files.callback(os.close, cin)
        cout = os.open("CONOUT$", os.O_RDWR | os.O_BINARY)
        files.callback(os.close, cout)
        console = Console(cin, cout)
        before = console.modes()

        def launch(*args):
            return subprocess.Popen([binary, *args], cwd=repo, env=env,
                                    stdin=cin, stdout=cout, stderr=cout)

        if not sandbox:
            shared = tmp / "shared space"
            shared.mkdir()
            process = launch("--instances", "2")
            try:
                console.expect("gx 1/2", process)
                console.line("/workspace add ../shared space")
                console.expect("saved_changed=true runtime_changed=true", process)
                console.line("/launch")
                console.expect("gx 3/3", process)
                console.line("/workspace list")
                console.expect("saved=true", process, after="additional directories:")
                console.line("/workspace clear")
                console.expect("additional directories: (none)", process)
                console.line("/quit")
                assert process.wait(timeout=10) == 0
                assert console.modes() == before
            finally:
                if process.poll() is None:
                    process.kill()
                    process.wait(timeout=10)

        process = launch()
        handle = None
        try:
            console.expect("gx>", process)
            console.line("Fix the failing test.")
            deadline = time.monotonic() + 90
            while not (repo / "child.pid").exists() and time.monotonic() < deadline:
                if process.poll() is not None:
                    break
                time.sleep(0.05)
            assert (repo / "child.pid").exists(), console.screen()
            pid = int((repo / "child.pid").read_text())
            open_process = winfunc("OpenProcess", wintypes.HANDLE, wintypes.DWORD,
                                   wintypes.BOOL, wintypes.DWORD)
            handle = checked(open_process(0x100000, False, pid))  # SYNCHRONIZE
            wait = winfunc("WaitForSingleObject", wintypes.DWORD, wintypes.HANDLE, wintypes.DWORD)
            assert wait(handle, 0) == 258, "worker exited before interrupt"
            # Register after launching gx so the application inherits normal Ctrl-C handling.
            signal.signal(signal.SIGINT, lambda *args: None)
            if sandbox:
                deadline = time.monotonic() + 5
                while not (repo / "provider-args").exists() and time.monotonic() < deadline:
                    time.sleep(0.05)
                argv = json.loads((repo / "provider-args").read_text())
                assert argv[:3] == ["run", "--mode", "remote"] and argv[-2:] == ["--", calls[4][1]["command"]], argv
            checked(console.interrupt(0, 0))
            console.expect("gx>", process, after="Interrupted.")
            assert wait(handle, 5000) == 0, "shell descendant survived cancellation"
            console.line("/quit")
            assert process.wait(timeout=10) == 0
            assert console.modes() == before, "console modes changed after exit"
            signal.signal(signal.SIGINT, signal.default_int_handler)
            listing = json.loads(subprocess.check_output(
                [binary, "sessions", "--json"], cwd=repo, env=env))
            session, = listing["sessions"]
            detail = json.loads(subprocess.check_output(
                [binary, "session", session["id"], "--tail", "1", "--json"], cwd=repo, env=env))
            turn, = detail["history"]
            assert turn["kind"] == "interrupted", turn
            stopped, = turn["execution"]["tool_steps"][-1]["tool_results"]
            assert (stopped["tool_call_id"], stopped["status"]) == ("w4-shell", "cancelled"), stopped
            process = launch("-resume")
            console.expect("want 5", process)
            console.line("/diff")
            console.expect("Shell activity", process)
            console.line("Summarize.")
            console.expect("gx>", process, after="Windows session resumed.")
            assert len(requests) == 6
            results = [m["content"] for m in requests[-1]["messages"] if m["role"] == "tool"]
            assert len(results) == 5 and "want 5" in results[0] and "ok" in results[3], results
            assert (repo / "effects").read_text().splitlines() == ["once"]
            winfunc("CloseHandle", wintypes.BOOL, wintypes.HANDLE)(handle)
            handle = None

            if sandbox:
                assert (repo / "provider-stopped").exists(), "provider missed the Windows break event"
                assert not (repo / "misplaced").exists(), "remote command executed locally"
                assert note.read_bytes() == original
                console.line("/quit")
                assert process.wait(timeout=10) == 0
                assert console.modes() == before
                return

            # A quiet monitor must survive its launching turn. Quitting gx must
            # reap its child even when the child has a separate console group.
            (repo / "child.pid").unlink()
            requests.clear()
            calls[:] = [("monitor", {"action": "start", "command": "python worker.py", "label": "worker"})]
            console.line("Watch the Windows worker.")
            console.expect("gx>", process, after="Watching the Windows worker.")
            assert len(requests) == 2
            result = requests[-1]["messages"][-1]["content"]
            assert "(worker) started" in result, result
            pid = int((repo / "child.pid").read_text())
            handle = checked(open_process(0x100000, False, pid))
            assert wait(handle, 0) == 258, "monitor child exited during its launching turn"
            console.line("/mode ask")
            console.expect("gx>", process, after="Permission mode: ask")
            requests.clear()
            calls[:] = [("read_file", {"path": "README.md"})]
            console.line("Read the workspace note.")
            console.expect("Allow? [y/N]", process, after="Read the workspace note.")
            (repo / "release-monitor").touch()
            deadline = time.monotonic() + 30
            while time.monotonic() < deadline:
                logs = list((storage / "monitors").glob("*/*.log"))
                if any("windows tick-32\n" in log.read_text() for log in logs):
                    break
                time.sleep(0.05)
            else:
                raise AssertionError(f"monitor output never reached its log: {logs}")
            assert len(requests) == 1, "provider continued before approval"
            console.line("y")
            console.expect("gx>", process, after="Received the held Windows monitor output.")
            delivered = list(monitor_events(requests[-1]))
            assert len(delivered) == 1, delivered
            event = delivered[0]
            assert (event["source"], event["agent"]) == ("monitor", "worker"), event
            body = event["message"]
            assert re.match(r"^\+[1-9]\d* earlier events? dropped\n", body), body
            assert len(re.findall(r"^\[\d+[sm] ago\]$", body, re.M)) == 20, body
            assert "windows tick-32" in body, body
            assert Path(event["output_file"]).read_text().splitlines() == [
                f"windows tick-{i}" for i in range(1, 33)
            ]
            assert any(m["role"] == "tool" and "Unrelated user edit" in m["content"]
                       for m in requests[-1]["messages"])
            console.line("/quit")
            assert process.wait(timeout=10) == 0
            assert wait(handle, 5000) == 0, "monitor descendant survived gx exit"
            assert console.modes() == before, "monitor session changed console modes"
        finally:
            if process.poll() is None:
                subprocess.run(["taskkill", "/F", "/T", "/PID", str(process.pid)], check=False)
                process.wait(timeout=10)
            if handle:
                if wait(handle, 0) == 258:
                    subprocess.run(["taskkill", "/F", "/PID", str(pid)], check=False)
                winfunc("CloseHandle", wintypes.BOOL, wintypes.HANDLE)(handle)
            server.shutdown()
            server.server_close()
    assert note.read_bytes() == original
    assert (repo / "effects").read_text().splitlines() == ["once", "once"]


if __name__ == "__main__":
    if sys.platform != "win32":
        raise SystemExit("Requires a native Windows console")
    if len(sys.argv) == 1:
        # Give this test its own console, even on a noninteractive Actions runner.
        with tempfile.TemporaryDirectory() as folder:
            tmp = Path(folder)
            binary = tmp / "gx.exe"
            root = Path(__file__).resolve().parents[2]
            subprocess.run(["go", "build", "-o", binary, "./cmd/gx"], check=True, cwd=root)
            for placement in ("local", "remote"):
                log = tmp / f"{placement}-console.log"
                with log.open("wb") as output:
                    result = subprocess.run([sys.executable, __file__, tmp, placement], timeout=240,
                                            stdout=output, stderr=output,
                                            creationflags=subprocess.CREATE_NEW_CONSOLE)
                if result.returncode:
                    raise SystemExit(log.read_text(errors="replace") or f"Exit code {result.returncode}")
    else:
        tmp, placement = Path(sys.argv[1]), sys.argv[2]
        exercise(tmp / placement, tmp / "gx.exe", sandbox=placement == "remote")
