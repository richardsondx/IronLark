"""Exercise the built CLI across real OpenSSH sessions in a disposable Linux container.

Requires Python 3.10+, Docker, ssh, ssh-keygen and Go. No host credentials,
bind mounts or model services are used. Package installation needs network access.
"""
import argparse
import os
from pathlib import Path
import shlex
import subprocess
import tempfile

from test_agent_pty import Terminal

REPO = Path(__file__).resolve().parents[1]


def run(*args, **kwargs):
    return subprocess.run(args, check=True, text=True, **kwargs)


def output(*args):
    return subprocess.check_output(args, text=True).strip()


def check(server, tmp, binary):
    docker = ["docker", "exec", server]
    arch = output(*docker, "uname", "-m")
    goarch = {"x86_64": "amd64", "aarch64": "arm64"}[arch]
    if not binary:
        binary = tmp / "lark"
        run("go", "build", "-o", binary, "./cmd/lark", cwd=REPO,
            env=dict(os.environ, GOOS="linux", GOARCH=goarch, CGO_ENABLED="0"))
    for key in ("host", "user"):
        run("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", tmp / key)
    for source, dest in [(binary, "/usr/local/bin/lark"), (tmp / "host", "/tmp/host"),
                         (tmp / "user.pub", "/tmp/authorized_keys"),
                         (REPO / "scripts/test_agent_pty.py", "/tmp/test_agent_pty.py")]:
        run("docker", "cp", source, f"{server}:{dest}")
    run(*docker, "sh", "-ec", """
        apk add --no-cache openssh-server openssh-keygen >/dev/null
        adduser -D operator
        passwd -d operator >/dev/null
        mkdir -p /run/sshd /home/operator/.config/lark /home/operator/.ssh
        cp /tmp/authorized_keys /home/operator/.ssh/authorized_keys
        chmod 700 /home/operator/.ssh
        chmod 600 /home/operator/.ssh/authorized_keys /tmp/host
        chmod 755 /usr/local/bin/lark
        ln -s /usr/local/bin/lark /usr/local/bin/lk
        printf 'graph:\n  enabled: false\nproviders:\n  openai:\n    base_url: http://127.0.0.1:8791/v1\n' >/home/operator/.config/lark/config.yaml
        printf 'OPENAI_API_KEY=offline-fixture\n' >/home/operator/.config/lark/.env
        chown -R operator:operator /home/operator
        /usr/sbin/sshd -E /tmp/sshd.log -o LogLevel=VERBOSE -f /dev/null -h /tmp/host -p 2222 -o AuthenticationMethods=publickey -o PasswordAuthentication=no -o AllowUsers=operator -o DisableForwarding=yes
    """)
    run("docker", "exec", "-d", "-u", "operator", "-w", "/tmp", server, "python3", "-c",
        "from test_agent_pty import Provider,HTTPServer; HTTPServer(('127.0.0.1',8791),Provider).serve_forever()")
    port = output("docker", "port", server, "2222/tcp").split(":")[-1]
    known = tmp / "known"
    known.write_text(f"[127.0.0.1]:{port} " + (tmp / "host.pub").read_text())
    ssh = ["ssh", "-F", "/dev/null", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes",
           "-o", "StrictHostKeyChecking=yes", "-o", f"UserKnownHostsFile={known}",
           "-o", "ConnectTimeout=5", "-i", str(tmp / "user"), "-p", port, "operator@127.0.0.1"]

    def remote(command):
        return output(*ssh, command)

    def agent(*args):
        return Terminal(tmp, dict(PATH=os.environ["PATH"], TERM="xterm-256color"),
                        command=[ssh[0], "-tt", *ssh[1:], shlex.join(["lk", "agent", "--color", "never", *args])])

    print("SSH", arch, remote("id -un && lk version"), flush=True)
    client = agent("--read-only", "/status")
    client.expect(b"read-only true")
    client.send(b"\x12stat")
    client.expect(b"find> stat")
    client.send(b"\x03")
    client.close(b"/exit\r")
    client = agent("check ^ERROR prefix")
    client.expect(b"Allow once")
    client.close(b"\x1d")
    client = agent("YES")
    client.expect(b"Allow once")
    client.send(b"\x1b[B")
    client.expect(b"> Always allow")
    remote("test ! -e marker")
    # Drop TCP without sending IronLark's detach key. Resume the same dialog.
    client.process.kill()
    client.process.wait(timeout=4)
    os.close(client.master)
    client = agent()
    client.expect(b"> Always allow")
    client.send(b"\x1b[A")
    client.expect(b"> Allow once")
    remote("test ! -e marker")
    client.send(b"\r")
    client.expect(b"Fixture complete")
    if remote("cat marker") != "ok":
        raise AssertionError("approved marker missing")
    client.close(b"/exit\r")
    print("PASS OpenSSH status, history, detach, dropped connection, approval and exit")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", type=Path, help="Linux executable matching Docker architecture")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as d:
        container = output("docker", "run", "--rm", "--init", "-d", "-p", "127.0.0.1::2222",
                           "python:3.12-alpine", "sleep", "600")
        try:
            check(container, Path(d), args.binary)
        except Exception:
            subprocess.run(["docker", "exec", container, "tail", "-12", "/tmp/sshd.log"])
            raise
        finally:
            run("docker", "rm", "-f", container, stdout=subprocess.DEVNULL)
