"""Run a WebAssembly tool turn in headless Chrome against a local fixture."""
import pathlib
import queue
import subprocess
import sys
import tempfile
import threading
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer

sdk = pathlib.Path(__file__).resolve().parents[1]
results = queue.Queue()
with tempfile.TemporaryDirectory() as temp:
    root = pathlib.Path(temp)
    (root / "sdk").symlink_to(sdk)
    for name, source in zip(("wasm_exec.js", "gx-acp.wasm", "gx-term.wasm"), sys.argv[1:], strict=True):
        (root / name).symlink_to(pathlib.Path(source).resolve())

    class Handler(SimpleHTTPRequestHandler):
        def __init__(self, *args, **kwargs):
            super().__init__(*args, directory=str(root), **kwargs)

        def do_POST(self):
            if self.path != "/result":
                self.send_error(404)
                return
            result = self.rfile.read(int(self.headers["Content-Length"])).decode()
            self.send_response(204)
            self.end_headers()
            results.put(result)

    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        url = f"http://127.0.0.1:{server.server_port}/sdk/testdata/browser-turn.html"
        with tempfile.TemporaryDirectory() as profile:
            chrome = subprocess.Popen(["google-chrome", "--headless", f"--user-data-dir={profile}", url])
            try:
                result = results.get(timeout=90)
                if result != "passed":
                    raise AssertionError(result)
                print("Chrome completed a gx WebAssembly workspace tool turn")
            finally:
                chrome.terminate()
                chrome.wait(timeout=10)
                server.shutdown()
