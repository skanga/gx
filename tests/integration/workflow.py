"""Exercise the compiled CLI in a controlling terminal against a scripted HTTP provider."""
import fcntl
import http.server
import json
import os
from pathlib import Path
import pty
import select
import shutil
import signal
import struct
import subprocess
import sys
import termios
import threading
import time

root, tmp = map(Path, sys.argv[1:])
binary = tmp / "gx"
steps = [
    ("shell", {"command": "go test ./..."}),
    ("read_file", {"path": "add.go"}),
    ("edit_file", {"path": "add.go", "old_string": "return a - b", "new_string": "return a + b"}),
    ("shell", {"command": "go test ./..."}),
    ("shell", {"command": "echo invoked >> count; sleep 60"}),
]


def stream(protocol, index, answer="Session continued."):
    if index < len(steps):
        name, args = steps[index]
        call = dict(name=name, arguments=json.dumps(args))
        if protocol == "chat":
            delta = {"tool_calls": [dict(index=0, type="function", id=f"call{index}", function=call)]}
        else:
            item = dict(call, type="function_call", call_id=f"call{index}", status="completed")
    elif protocol == "chat":
        delta = {"content": answer}
    else:
        item = {"type": "message", "content": [{"type": "output_text", "text": answer}]}
    if protocol == "chat":
        reason = "tool_calls" if index < len(steps) else "stop"
        data = [json.dumps({"choices": [{"delta": delta, "finish_reason": reason}]}), "[DONE]"]
    else:
        data = [json.dumps({"type": "response.completed", "response": {"status": "completed", "output": [item]}})]
    return "".join("data: " + x + "\n\n" for x in data).encode()


stream_interrupted = threading.Event()


class Fixture(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if request.get("messages", [{}])[-1].get("content") == "Stream until interrupted.":
            chunk = b'data: {"choices":[{"delta":{"content":"Streaming now"}}]}\n\n'
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Content-Length", str(len(chunk) + 100))
            self.end_headers()
            self.wfile.write(chunk)
            self.wfile.flush()
            stream_interrupted.wait(15)
            self.close_connection = True
            return
        if request.get("tools"):
            requests.append(request)
            body = stream(protocol, len(requests) - 1)
        else:
            reviews.append(request)
            body = stream(protocol, len(steps), json.dumps({"allow": True, "reason": "Fixture-approved test command."}))
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


try:
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Fixture)
except PermissionError:
    server = None
    overlay = tmp / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(root / "cmd/gx/fixture_dial.go"):
                                              str(root / "tests/integration/testdata/fixture_dial.go")}}))
    flags = ["-overlay", str(overlay)]
else:
    flags = []
    threading.Thread(target=server.serve_forever, daemon=True).start()
if os.environ.get("GX_FIXTURE_RACE") == "1":
    flags.append("-race")
subprocess.run(["go", "build", "-buildvcs=false", *flags, "-o", binary, "./cmd/gx"], check=True, cwd=root)


class Terminal:
    def __init__(self, resume=False):
        request_read, request_write = os.pipe()
        reply_read, reply_write = os.pipe()
        port = server.server_port if server else 80
        env = dict(os.environ, GX_HOME=str(repo.parent / "state"), GX_MODEL="fixture",
                   GX_PROVIDER=protocol, GX_MODE="auto", GX_API_KEY="fixture",
                   GX_BASE_URL=f"http://127.0.0.1:{port}/v1", GX_FIXTURE_READ=str(reply_read), GX_FIXTURE_WRITE=str(request_write))
        ready, start = os.pipe()
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            os.close(start)
            os.read(ready, 1)
            os.close(ready)
            for fd in (reply_read, request_write):
                os.set_blocking(fd, False)
                os.set_inheritable(fd, True)
            os.chdir(repo)
            os.execve(binary, [str(binary)] + (["-resume"] if resume else []), env)
        os.close(ready)
        self.original_mode = termios.tcgetattr(self.fd)
        os.write(start, b"1")
        os.close(start)
        os.close(reply_read)
        os.close(request_write)
        if not server:
            def serve():
                class PipeFixture(Fixture):
                    def setup(self):
                        self.rfile = os.fdopen(request_read, "rb")
                        self.wfile = os.fdopen(reply_write, "wb", buffering=0)
                PipeFixture(None, ("localhost", 0), None)
            threading.Thread(target=serve, daemon=True).start()
        else:
            os.close(request_read)
            os.close(reply_write)
        self.buf = b""
        self.output = b""
        fcntl.ioctl(self.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 32, 100, 0, 0))
        self.expect(b"gx> ")

    def expect(self, needle):
        deadline = time.monotonic() + 15
        while needle not in self.buf:
            if not select.select([self.fd], [], [], max(0, deadline - time.monotonic()))[0]:
                raise AssertionError((needle, self.output[-4000:]))
            try:
                chunk = os.read(self.fd, 65536)
            except OSError as exc:
                raise AssertionError((needle, self.output[-4000:])) from exc
            if b"Error: provider" in chunk:
                raise AssertionError((needle,self.output[-4000:],chunk))
            if not chunk:
                raise AssertionError((needle, self.output[-4000:]))
            self.buf += chunk
            self.output += chunk
        _, self.buf = self.buf.split(needle, 1)

    def send(self, line):
        os.write(self.fd, line + b"\n")

    def close(self, kill=False, terminate=False):
        if kill:
            os.kill(self.pid, signal.SIGKILL)
        elif terminate:
            os.kill(self.pid, signal.SIGTERM)
        else:
            self.send(b"/quit")
        _, status = os.waitpid(self.pid, 0)
        if not kill:
            assert termios.tcgetattr(self.fd) == self.original_mode, "terminal modes were not restored"
        os.close(self.fd)
        assert kill or status == 0, status


for protocol, crash in [("chat", False), ("codex", False), ("chat", True)]:
    requests, reviews = [], []
    repo = tmp / (protocol + ("-crash" if crash else "")) / "repo"
    shutil.copytree(root / "testdata/failing-test", repo)
    subprocess.run(["git", "init", "-q"], cwd=repo, check=True)
    subprocess.run(["git", "add", "."], cwd=repo, check=True)
    note = repo / "README.md"
    note.write_text(note.read_text() + "User's unrelated edit.\n")
    original = note.read_bytes()
    t = Terminal()
    if protocol == "chat" and not crash:
        # Edit in the middle of a command, resize, then recall it from history.
        os.write(t.fd, b"/mde")
        t.expect(b"gx> /mde")
        fcntl.ioctl(t.fd, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 60, 0, 0))
        t.send(b"\x1b[D\x1b[Do")
        t.expect(b"Permission mode: auto")
        t.send(b"\x1b[A ask")
        t.expect(b"Permission mode: ask")
        t.send(b"\x1b[A\x17auto")
        t.expect(b"Permission mode: auto")
    t.send(b"Fix the failing test and verify the change.")
    t.expect(b"want 5")
    t.expect(b"+\treturn a + b")
    t.expect(b"sleep 60")
    deadline = time.monotonic() + 5
    while not (repo / "count").exists() and time.monotonic() < deadline:
        time.sleep(0.01)
    assert (repo / "count").read_text() == "invoked\n"
    if crash:
        t.close(kill=True)
    else:
        os.write(t.fd, b"\x03")
        t.expect(b"Interrupted.")
        t.expect(b"gx> ")
        t.close()
    t = Terminal(True)
    assert (b"Unknown outcome" in t.output) == crash
    t.send(b"/diff")
    t.expect(b"+\treturn a + b")
    t.expect(b"gx> ")
    t.send(b"Summarize the result.")
    t.expect(b"Session continued.")
    t.expect(b"gx> ")
    if protocol == "chat" and not crash:
        t.send(b"Stream until interrupted.")
        t.expect(b"Streaming now")
        os.write(t.fd, b"/hel")
        t.expect(b"gx> /hel")
        cancel_started = time.monotonic()
        os.write(t.fd, b"\x03")
        t.expect(b"Interrupted.")
        assert time.monotonic() - cancel_started < 5, "slow provider blocked cancellation"
        t.expect(b"gx> /hel")
        t.send(b"p")
        t.expect(b"Show commands and keys")
        stream_interrupted.set()
        t.close(terminate=True)
    else:
        t.close()
    assert reviews, "auto mode must review the nonroutine shell command"
    assert len(requests) == 6
    history = requests[-1].get("messages") or requests[-1]["input"]
    results = [m.get("content", m.get("output")) for m in history
               if m.get("role") == "tool" or m.get("type") == "function_call_output"]
    assert len(results) == 5, results
    assert "want 5" in results[0] and "ok" in results[3], results
    assert (repo / "count").read_text() == "invoked\n" and note.read_bytes() == original
    print(protocol, "crash" if crash else "interrupt", "passed")
