"""Compare two local executables on Linux. Usage: python3 startup.py GX FX"""
import fcntl
import os
from pathlib import Path
import pty
import select
import signal
import statistics
import struct
import subprocess
import sys
import tempfile
import termios
import time


def interactive(exe, name, env, cwd):
    master, slave = pty.openpty()
    fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 35, 100, 0, 0))

    def control_terminal():
        os.setsid()
        fcntl.ioctl(0, termios.TIOCSCTTY, 0)

    start = time.perf_counter()
    p = subprocess.Popen([exe], cwd=cwd, env=env, stdin=slave, stdout=slave, stderr=slave,
                         preexec_fn=control_terminal)
    os.close(slave)
    try:
        sample = b""
        needle = b"gx> " if name == "gx" else b"Run /help for commands"
        while needle not in sample:
            if not select.select([master], [], [], 5)[0]:
                raise RuntimeError(f"{name} did not render its prompt")
            sample += os.read(master, 65536)
        latency = (time.perf_counter() - start) * 1000
        rss = next(int(s.split()[1]) for s in Path(f"/proc/{p.pid}/status").read_text().splitlines()
                   if s.startswith("VmRSS:"))
        return latency, rss / 1024
    finally:
        p.send_signal(signal.SIGTERM)
        try:
            p.wait(timeout=3)
        except subprocess.TimeoutExpired:
            p.kill()
            p.wait()
        os.close(master)


with tempfile.TemporaryDirectory() as directory:
    # Keep profiles, credentials and project instructions out of the measurement.
    env = {"PATH": os.environ["PATH"], "HOME": directory, "GX_HOME": directory + "/gx-home",
           "TERM": "xterm-256color", "FX_DISABLE_KEYCHAIN": "1",
           "AI_GATEWAY_API_KEY": "benchmark-synthetic-key"}
    repo = Path(directory, "repo")
    repo.mkdir()
    subprocess.run(["git", "init", "-q"], cwd=repo, check=True)
    for name, arg in zip(("gx", "fx"), sys.argv[1:], strict=True):
        exe = Path(arg).resolve()
        times = []
        samples = []
        for i in range(21):
            start = time.perf_counter()
            subprocess.run([exe, "help"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                           cwd=repo, env=env, check=True)
            elapsed = (time.perf_counter() - start) * 1000
            prompt = interactive(exe, name, env, repo)
            if i:
                times.append(elapsed)
                samples.append(prompt)
        latency, memory = zip(*samples)
        print(f"{name}: median help {statistics.median(times):.2f} ms (mean {statistics.mean(times):.2f}), "
              f"first prompt {statistics.median(latency):.2f} ms, "
              f"prompt RSS {statistics.median(memory):.2f} MiB, file {exe.stat().st_size:,} bytes")
