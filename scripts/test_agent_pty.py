"""Offline terminal smoke test. Run after make build on macOS or Linux."""
import errno
import fcntl
import json
import os
from pathlib import Path
import pty
import select
import struct
import subprocess
import tempfile
import termios
import threading
import time
from http.server import BaseHTTPRequestHandler, HTTPServer

BINARY = Path(__file__).resolve().parents[1] / "bin/lark"


class Provider(BaseHTTPRequestHandler):
    calls = 0

    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        if not Provider.calls and b"check ^ERROR prefix" not in body:
            raise AssertionError("initial prompt was modified")
        Provider.calls += 1
        action = dict(id="fixture", type="run_shell", title="Write marker",
                      command="printf ok > marker")
        reply = dict(summary="Review the marker" if Provider.calls == 1 else "Fixture complete",
                     actions=[action] if Provider.calls == 1 else [dict(type="finish")])
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps({"output_text": json.dumps(reply)}).encode())


class Terminal:
    def __init__(self, root, env, *args, command=None):
        self.master, slave = pty.openpty()
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 92, 0, 0))
        self.process = subprocess.Popen(command or [BINARY, "agent", "--color", "never", *args],
                                        env=env, cwd=root, stdin=slave, stdout=slave, stderr=slave)
        os.close(slave)
        self.buffer = b""

    def expect(self, text):
        deadline = time.monotonic() + 8
        while text not in self.buffer:
            if time.monotonic() > deadline:
                raise AssertionError((text, self.buffer[-600:]))
            if select.select([self.master], [], [], 0.1)[0]:
                self.buffer += os.read(self.master, 65536)
        self.buffer = self.buffer.split(text, 1)[1]

    def send(self, data):
        os.write(self.master, data)

    def close(self, keys):
        self.send(keys)
        self.expect(b"\033[?1049l")
        # Drain the PTY while ssh flushes its disconnect message and restores modes.
        deadline = time.monotonic() + 5
        while self.process.poll() is None and time.monotonic() < deadline:
            if select.select([self.master], [], [], 0.05)[0]:
                try:
                    if not os.read(self.master, 65536):
                        break
                except OSError as exc:
                    if exc.errno != errno.EIO:
                        raise
                    break
        if self.process.wait(timeout=2) != 0:
            raise AssertionError("terminal client failed")
        os.close(self.master)


def smoke(root, port):
    env = dict(PATH=os.environ["PATH"], HOME=str(root), TERM="xterm-256color",
               OPENAI_API_KEY="offline-fixture", XDG_DATA_HOME=str(root),
               XDG_CONFIG_HOME=str(root / "cfg"))
    config = root / "cfg/lark/config.yaml"
    config.parent.mkdir(parents=True)
    config.write_text("graph:\n  enabled: false\nproviders:\n  openai:\n"
                      f"    base_url: http://127.0.0.1:{port}/v1\n")
    try:
        client = Terminal(root, env, "--read-only", "/status")
        client.expect(b"read-only true")
        client.send(b"\x12stat")
        client.expect(b"find> stat")
        client.send(b"\x03")
        client.expect(b"> ")
        client.close(b"/exit\r")
        if Provider.calls:
            raise AssertionError("local controls contacted the model")
        client = Terminal(root, env, "check ^ERROR prefix")
        client.expect(b"Allow once")
        client.close(b"\x1d")
        client = Terminal(root, env, "YES")
        client.expect(b"Allow once")
        client.send(b"\x1b[B")
        client.expect(b"> Always allow")
        if (root / "marker").exists() or Provider.calls != 1:
            raise AssertionError("reconnect accepted a pending approval")
        # Positive control. An explicit Allow once must actually write the marker.
        client.send(b"\x1b[A\r")
        client.expect(b"Fixture complete")
        if (root / "marker").read_text() != "ok":
            raise AssertionError("approved action failed")
        client.close(b"/exit\r")
        print("PASS local status, history, detach, pending approval, explicit execution, exit")
    finally:
        for record in (root / "lark/agents").glob("*.json"):
            if json.loads(record.read_text()).get("state") == "live":
                subprocess.run([BINARY, "agent", "stop", record.stem],
                               env=env, cwd=root, timeout=6, capture_output=True)


if __name__ == "__main__":
    with HTTPServer(("127.0.0.1", 0), Provider) as server, tempfile.TemporaryDirectory(dir="/tmp") as d:
        threading.Thread(target=server.serve_forever, daemon=True).start()
        smoke(Path(d), server.server_port)
