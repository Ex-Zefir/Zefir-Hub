"""Use the piped installer on a fresh, network-restricted GitHub Actions VM."""

import errno
from contextlib import contextmanager
import hmac
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import select
import signal
import ssl
import subprocess
import sys
import time
import urllib.parse


UNIT = "zefir-hub.service"
CONFIG = "/etc/zefir-hub/hub.env"
DB = "/var/lib/zefir-hub/hub.db"
BINARY = "/usr/local/bin/zefir-hub"
UNIT_FILE = "/etc/systemd/system/" + UNIT
MENU = "Выберите действие"
FIXTURE = "ZEFIR_URL=https://127.0.0.1:18443 ZEFIR_OWNER=42 ZEFIR_BOT_TOKEN=42:ci_fixture"
ORIGIN = "https://127.0.0.1:18443"
CERT = "/run/zefir-test.pem"
AGENT = "/usr/local/bin/zefir-agent"
AGENT_UNIT = "zefir-agent.service"
AGENT_CONFIG = "/etc/zefir-agent/config.json"
CURRENT = "v0.6.3"
BOOT = Path("/proc/sys/kernel/random/boot_id")


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def check_runner():
    if (sys.platform != "linux" or os.environ.get("GITHUB_ACTIONS") != "true"
            or os.environ.get("SMOKE_MACHINE") != "github-hosted"):
        raise SystemExit("Run only on a disposable GitHub-hosted Linux runner")
    require(Path.cwd() == Path(os.environ["GITHUB_WORKSPACE"]).resolve(), "Run from checkout root")
    require(os.geteuid() != 0 and Path("/run/systemd/system").is_dir(), "Expected an Actions VM with systemd")
    require(Path("dist/install.sh").is_file(), "Build the release into dist first")
    for unit in (UNIT, AGENT_UNIT):
        policy = Path(f"/run/systemd/system/{unit}.d/test.conf").read_text().splitlines()
        require("IPAddressDeny=any" in policy and "Environment=HTTPS_PROXY=http://127.0.0.1:19090" in policy,
                "Set up the CI network restrictions before installing the test services")


def pristine():
    for service in ("zefir-hub", "zefir-agent"):
        for path in (f"/etc/{service}", f"/opt/{service}", f"/var/lib/{service}",
                     f"/usr/local/bin/{service}", f"/etc/systemd/system/{service}.service",
                     f"/lib/systemd/system/{service}.service", f"/usr/lib/systemd/system/{service}.service"):
            require(not os.path.lexists(path), "Refusing to touch existing path " + path)
        for db in ("passwd", "group"):
            result = subprocess.run(["getent", db, service], stdout=subprocess.DEVNULL, timeout=5)
            require(result.returncode == 2, f"Unexpected {db} entry for {service}")


def menu(*answers, code=""):
    """Wait for each visible prompt before typing. stdin remains a pipe."""
    check_runner()
    import pty

    args = "bash -s --"
    if code:
        args = f"env SSL_CERT_FILE={CERT} bash -s -- --menu"
    command = 'cat dist/install.sh | sudo -n ' + args + ' --from "file://$PWD/dist"'
    pid, fd = pty.fork()
    if not pid:
        try:
            os.execve("/bin/bash", ["bash", "-o", "pipefail", "-c", command],
                      {"PATH": "/usr/bin:/bin", "TERM": "xterm", "LANG": "C.UTF-8"})
        finally:
            os._exit(127)
    pending = list(answers)
    received = bytearray()
    offset = 0
    deadline = time.monotonic() + 90
    exited = False
    try:
        while True:
            left = deadline - time.monotonic()
            prompt = pending[0][0] if pending else "installer exit"
            if left <= 0 or not select.select([fd], [], [], left)[0]:
                raise TimeoutError("Installer timed out waiting for " + prompt)
            try:
                data = os.read(fd, 8192)
            except OSError as err:
                if err.errno != errno.EIO:
                    raise
                break
            if not data:
                break
            received.extend(data)
            require(len(received) < 256 * 1024, "Unexpected installer output volume")
            text = re.sub(r"\x1b\[[0-9;]*[a-zA-Z]", "", received.decode("utf-8", "ignore"))
            if pending:
                marker, answer = pending[0]
                start = text.find(marker, offset)
                if start >= 0:
                    if not offset:
                        require("Zefir Hub" in text[:start], "Missing menu header")
                    pending.pop(0)
                    offset = start + len(marker)
                    if (code and answer == code) or answer == "42:ci_fixture":
                        # The prompt can appear just before read -s disables echo.
                        import termios
                        time.sleep(0.1)
                        hidden_deadline = time.monotonic() + 3
                        while termios.tcgetattr(fd)[3] & termios.ECHO:
                            require(time.monotonic() < hidden_deadline, "Secret input left terminal echo enabled")
                            time.sleep(0.01)
                    os.write(fd, (answer + "\n").encode())
        _, status = os.waitpid(pid, 0)
        exited = True
        rc = os.waitstatus_to_exitcode(status)
        require(not pending, f"Installer exited ({rc}) before {prompt}")
        require(rc == 0, f"Installer exited with status {rc}")
        require(b"42:ci_fixture" not in received, "Installer echoed the bot token")
        require(not code or code.encode() not in received, "Installer echoed the registration code")
    except Exception:
        log = received.decode("utf-8", "replace").replace("42:ci_fixture", "[fixture]")
        if code:
            log = log.replace(code, "[registration code]")
        log = re.sub(r"\x1b\[[0-9;]*[a-zA-Z]|[\x00-\x09\x0b-\x1f]", "", log)
        log = re.sub(r"[a-zA-Z0-9_+/=-]{24,}", "[redacted]", log)
        for line in log[-1800:].splitlines():
            print("PTY | " + line, file=sys.stderr)
        raise
    finally:
        os.close(fd)
        if not exited:
            try:
                os.killpg(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            os.waitpid(pid, 0)


def output(*args):
    return subprocess.check_output(args, timeout=10, text=True).strip()


def identity():
    # Never print config values. The DB may change while running, so compare
    # its device and inode rather than taking an inconsistent live checksum.
    require(output("sudo", "-n", "stat", "-c", "%u:%a", CONFIG) == "0:600", "Unsafe hub.env permissions")
    subprocess.run(["sudo", "-n", "test", "-s", DB], check=True, timeout=10)
    return (output("sudo", "-n", "sha256sum", CONFIG),
            output("sudo", "-n", "stat", "-c", "%d:%i", DB))


def running(version=CURRENT):
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        conn = http.client.HTTPConnection("127.0.0.1", 8787, timeout=2)
        try:
            conn.request("GET", "/healthz")
            response = conn.getresponse()
            health = json.load(response)
            if response.status == 200 and health.get("status") == "ok" and health.get("version") == version:
                break
        except (OSError, http.client.HTTPException):
            pass
        finally:
            conn.close()
        time.sleep(0.5)
    else:
        raise RuntimeError("Panel did not become healthy on loopback")
    require(output("systemctl", "is-active", UNIT) == "active", "Panel is not active")
    invocation = output("systemctl", "show", "-p", "InvocationID", "--value", UNIT)
    require(len(invocation) == 32 and os.access(BINARY, os.X_OK), "Missing active service or executable")
    return invocation


class LocalProxy(BaseHTTPRequestHandler):
    """TLS termination for the real agent and panel, with no external targets."""

    def forward(self):
        upstream = http.client.HTTPConnection("127.0.0.1", 8787, timeout=60)
        try:
            data = self.rfile.read(int(self.headers.get("Content-Length", 0)))
            upstream.request(self.command, self.path, data, dict(self.headers))
            response = upstream.getresponse()
            self.send_response(response.status)
            for key in ("Content-Type", "Set-Cookie"):
                if response.getheader(key):
                    self.send_header(key, response.getheader(key))
            self.end_headers()
            self.wfile.write(response.read())
        except (OSError, http.client.HTTPException):
            # A poll may straddle a planned restart of the panel.
            self.close_connection = True
        finally:
            upstream.close()

    do_GET = do_POST = forward

    def log_message(self, *_):
        pass


def relay():
    check_runner()
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    ctx.load_cert_chain(CERT, "fixture.key")
    with ThreadingHTTPServer(("127.0.0.1", 18443), LocalProxy) as server:
        server.socket = ctx.wrap_socket(server.socket, server_side=True)
        server.serve_forever()


class Panel:
    def __init__(self):
        self.ctx = ssl.create_default_context(cafile=CERT)
        self.headers = {"Origin": ORIGIN, "X-Zefir": "1", "Content-Type": "application/json"}

    def post(self, path, body):
        conn = http.client.HTTPSConnection("127.0.0.1", 18443, context=self.ctx, timeout=10)
        try:
            conn.request("POST", path, json.dumps(body), self.headers)
            response = conn.getresponse()
            require(response.status == 200, f"{path} failed with HTTP {response.status}")
            if response.getheader("Set-Cookie"):
                self.headers["Cookie"] = response.getheader("Set-Cookie").split(";")[0]
            return json.load(response)
        finally:
            conn.close()

    def login(self):
        # A synthetic Mini App payload authorizes only this isolated fixture.
        data = {"auth_date": str(int(time.time())), "user": '{"id":42}'}
        key = hmac.digest(b"WebAppData", b"42:ci_fixture", "sha256")
        payload = "\n".join(f"{k}={v}" for k, v in sorted(data.items())).encode()
        data["hash"] = hmac.digest(key, payload, "sha256").hex()
        self.post("/api/auth", {"initData": urllib.parse.urlencode(data)})

    def register(self):
        self.post("/api/action/settings", {"interval": 5})
        node = self.post("/api/action/newNode", {"name": "CI"})
        self.node_id = node["id"]
        return node["code"]

    def report(self, version, after=0):
        deadline = time.monotonic() + 60
        while time.monotonic() < deadline:
            nodes = self.post("/api/action/state", {})["nodes"]
            require(len(nodes) == 1 and nodes[0]["id"] == self.node_id, "Registration changed")
            node = nodes[0]
            report = node["report"]
            if node["last"] > after and report.get("version") == version:
                require(report["bootId"] == BOOT.read_text().strip() and report["memTotal"] > 0,
                        "Unexpected test host or missing metrics")
                require(not report["allowReboot"], "Unexpected reboot permission")
                return node["last"]
            time.sleep(1)
        raise RuntimeError(f"No fresh report for agent {version}")


@contextmanager
def panel():
    # Keep the parent process single-threaded when forking the installer PTY.
    proxy = subprocess.Popen([sys.executable, "-B", __file__, "--relay"])
    try:
        client = Panel()
        for _ in range(60):
            require(proxy.poll() is None, "Local TLS proxy exited")
            try:
                client.login()
                break
            except ConnectionRefusedError:
                time.sleep(0.2)
        else:
            raise RuntimeError("Local TLS proxy failed to start")
        yield client
    finally:
        proxy.terminate()
        proxy.wait(timeout=10)


def registration():
    require(output("sudo", "-n", "stat", "-c", "%u:%a", AGENT_CONFIG) == "0:640",
            "Unsafe agent configuration permissions")
    return output("sudo", "-n", "sha256sum", AGENT_CONFIG)


def agent_active(version):
    require(output("systemctl", "is-active", AGENT_UNIT) == "active", "Agent did not start")
    require(output(AGENT, "--version") == version, "Incorrect installed agent version")
    require(not os.path.lexists("/run/zefir-agent-reboot.sock"), "Reboot socket enabled unexpectedly")
    return output("systemctl", "show", "-p", "InvocationID", "--value", AGENT_UNIT)


def exercise_agent(client):
    code = client.register()
    menu((MENU, "2"), ("HTTPS-адрес панели", ORIGIN), ("Разрешить уполномоченным", "no"),
         ("Одноразовый код из панели", code), code=code)
    client.report(CURRENT)
    original = registration()
    first = agent_active(CURRENT)
    prompt = "Для подтверждения введите zefir-agent"
    menu((MENU, "6"), (prompt, "wrong-confirmation"))
    require(agent_active(CURRENT) == first, "Cancelled agent removal restarted the service")
    menu((MENU, "6"), (prompt, "zefir-agent"))
    require(registration() == original, "Agent removal lost its registration")
    for path in (AGENT, "/etc/systemd/system/" + AGENT_UNIT, "/run/zefir-agent-observer.sock"):
        require(not os.path.lexists(path), "Removal left " + path)
    removed = int(time.time())
    menu((MENU, "2"), ("Восстановить службу", "yes"))
    require(agent_active(CURRENT) != first and registration() == original,
            "Reinstalled agent did not resume its original registration")
    client.report(CURRENT, removed)
    print("Agent installed, removed and restored with the same registration and fresh metrics.", flush=True)


def exercise_control(client):
    check_runner()
    unit = "hub-ci-example.service"
    path = "/run/systemd/system/" + unit
    require(not os.path.lexists(path), "Unexpected fixture unit")
    subprocess.run(["sudo", "-n", "tee", path], input="[Service]\nExecStart=/usr/bin/sleep 600\n",
                   stdout=subprocess.DEVNULL, check=True, text=True, timeout=10)
    target = "systemd:" + unit
    output("sudo", "-n", AGENT, "--control-allow", target)
    client.post("/api/action/node", {"id":client.node_id,"name":"CI","day":1,"units":[unit]})
    for _ in range(40):
        report = client.post("/api/action/state", {})["nodes"][0]["report"]
        if report.get("control") and report.get("services"):
            break
        time.sleep(1)
    else:
        raise RuntimeError("Control socket unavailable")
    for op in ("start", "restart", "stop"):
        payload = {"op":op,"targets":[{"node":client.node_id,"target":target}]}
        ticket = client.post("/api/action/batch", payload)["ticket"]
        client.post("/api/action/confirm", {"ticket":ticket})
        for _ in range(55):
            batch = client.post("/api/action/state", {})["batch"]
            if batch["Done"]:
                require(batch["Steps"][0]["State"]=="ok", op+" failed "+batch["Status"])
                break
            time.sleep(1)
        else:
            raise RuntimeError("Service operation timed out")
        expected = "inactive" if op=="stop" else "active"
        require(output("systemctl","show","-p","ActiveState","--value",unit)==expected,"Wrong unit state")
        print("Verified service operation",op,flush=True)
    output("sudo", "-n", AGENT, "--control-allow")


def main():
    check_runner()
    pristine()
    menu((MENU, "99"), (MENU, "0"))
    pristine()
    print("Invalid menu choice retried. Exit left the VM unchanged.", flush=True)

    menu((MENU, "1"), ("HTTPS-адрес панели", ORIGIN), ("Числовой Telegram ID владельца", "42"),
         ("Токен Telegram-бота", "42:ci_fixture"), ("Имя бота без @", ""), ("Токен Globalping", ""))
    first = running()
    original = identity()
    print("Installed panel via piped installer and controlling terminal.", flush=True)

    menu((MENU, "5"), ("Для подтверждения введите zefir-hub", "wrong-confirmation"))
    require(running() == first and identity() == original, "Cancelled removal changed the running panel")
    menu((MENU, "5"), ("Для подтверждения введите zefir-hub", "zefir-hub"))
    require(not os.path.lexists(BINARY) and not os.path.lexists(UNIT_FILE), "Removal left installed files")
    state = subprocess.run(["systemctl", "show", "-p", "LoadState", "--value", UNIT],
                           capture_output=True, text=True, timeout=10)
    require(state.returncode in (0, 4) and state.stdout.strip() == "not-found", "Removed unit remains loaded")
    require(identity() == original, "Removal lost the configuration or database")
    print("Confirmed removal preserved both configuration and database.", flush=True)

    menu((MENU, "1"), ("Восстановить", "yes"))
    require(running() != first and identity() == original, "Panel failed to resume its original data")
    print("Restored panel is healthy. Original database and configuration preserved.", flush=True)
    with panel() as client:
        exercise_agent(client)
        exercise_control(client)


if __name__ == "__main__":
    if sys.argv[1:] == ["--relay"]:
        relay()
    else:
        main()
