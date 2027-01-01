"""Exercise the installed services with local TLS on a disposable Actions VM."""
import hashlib
import hmac
import http.client
import json
import os
import pathlib
import ssl
import subprocess
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

if os.environ.get("GITHUB_ACTIONS") != "true" or os.environ.get("SMOKE_MACHINE") != "github-hosted":
    raise SystemExit("Run only on a fresh GitHub-hosted runner")

origin = "https://127.0.0.1:18443"
cert = "/run/zefir-test.pem"
mode = os.environ.get("SMOKE_MODE", "")
if mode not in ("", "legacy", "https"):
    raise SystemExit("Unknown SMOKE_MODE")
expected = "v0.2.0" if mode else "v0.1.0"
initial = "v0.1.9" if mode == "https" else "v0.1.0"
arch = os.environ["TARGET_ARCH"]
assert arch in ("amd64", "arm64")
downloaded = threading.Event()


class LocalTLS(BaseHTTPRequestHandler):
    def forward(self):
        upstream = http.client.HTTPConnection("127.0.0.1", 8787, timeout=60)
        try:
            body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
            upstream.request(self.command, self.path, body, dict(self.headers))
            response = upstream.getresponse()
            self.send_response(response.status)
            for name in ("Content-Type", "Set-Cookie", "Content-Length"):
                if response.getheader(name):
                    self.send_header(name, response.getheader(name))
            self.end_headers()
            self.wfile.write(response.read())
            if self.command == "GET" and self.path.startswith("/api/agent/update/") and response.status == 200:
                downloaded.set()
        finally:
            upstream.close()

    do_GET = do_POST = forward

    def log_message(self, *_):
        pass


server = ThreadingHTTPServer(("127.0.0.1", 18443), LocalTLS)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(cert, "fixture.key")
server.socket = ctx.wrap_socket(server.socket, server_side=True)
threading.Thread(target=server.serve_forever, daemon=True).start()
client = ssl.create_default_context(cafile=cert)
headers = {"Origin": origin, "X-Zefir": "1", "Content-Type": "application/json"}


def api(path, body=None):
    conn = http.client.HTTPSConnection("127.0.0.1", 18443, context=client, timeout=25)
    try:
        conn.request("POST" if body is not None else "GET", path,
                     json.dumps(body) if body is not None else None, headers)
        res = conn.getresponse()
        if res.status != 200:
            raise RuntimeError(f"{path}: HTTP {res.status}")
        if res.getheader("Set-Cookie"):
            headers["Cookie"] = res.getheader("Set-Cookie").split(";")[0]
        return json.loads(res.read())
    finally:
        conn.close()


def login():
    # Synthetic Mini App fixture. No external Telegram account is used.
    data = {"auth_date": str(int(time.time())), "user": '{"id":42}'}
    key = hmac.digest(b"WebAppData", b"42:ci_fixture", "sha256")
    message = "\n".join(f"{k}={v}" for k, v in sorted(data.items())).encode()
    data["hash"] = hmac.new(key, message, hashlib.sha256).hexdigest()
    api("/api/auth", {"initData": urllib.parse.urlencode(data)})


assert api("/healthz")["version"] == expected
login()
api("/api/action/settings", {"interval": 20 if mode else 5})
node = api("/api/action/newNode", {"name": "CI"})
api("/api/action/node", {"id": node["id"], "name": "CI", "day": 1, "units": ["zefir-hub.service"]})
binary = pathlib.Path("old-agent" if mode else "test-agent")
if not mode:
    subprocess.run(["curl", "-fsS", "--cacert", cert, origin + "/downloads/" + arch,
                    "-o", str(binary)], check=True)
    assert binary.read_bytes() == pathlib.Path("/opt/zefir-hub/zefir-agent-linux-" + arch).read_bytes()
binary.chmod(0o700)
command = "./" + str(binary)
assert subprocess.check_output([command, "--version"], text=True, timeout=10).strip() == initial
subprocess.run(["sudo", "env", "SSL_CERT_FILE=" + cert, command, "--install",
                "--panel", origin, "--code-stdin"], input=node["code"] + "\n", text=True,
               check=True, timeout=80)
print("Agent enrolled over HTTPS", flush=True)


def check_report(after, version, updated=False):
    deadline = time.monotonic() + (200 if updated else 60)
    while time.monotonic() < deadline:
        nodes = api("/api/action/state", {})["nodes"]
        assert len(nodes) == 1
        info = nodes[0]
        assert info["id"] == node["id"]
        report = info["report"]
        if updated and info["agent"].get("phase") == "failed":
            raise RuntimeError("Agent update failed: " + info["agent"]["message"])
        if (info["last"] > after and report.get("services")
                and (not updated or info["agent"].get("phase") == "done")):
            assert report["memTotal"] > 0 and report["uptime"] > 0
            assert report["version"] == version and report["arch"] == arch
            assert not report["allowReboot"]
            assert report["services"][0]["state"] == "running", report["services"][0]["state"]
            if mode:
                assert report["id"] == node["id"] and report["bootId"] == boot
                assert info["name"] == "CI" and info["units"] == ["zefir-hub.service"]
                assert info["day"] == 1
            if updated:
                assert report["canUpdate"] and not report.get("updateError")
                assert not info["agent"]["busy"] and not info["agent"]["available"]
            return info
        time.sleep(1)
    raise RuntimeError("No current report with the monitored systemd service")


def config_identity():
    # Compare registration bytes and permissions without reading or logging the token.
    path = "/etc/zefir-agent/config.json"
    digest = subprocess.check_output(["sudo", "-n", "sha256sum", path], timeout=10)
    metadata = subprocess.check_output(["sudo", "-n", "stat", "-c", "%u:%g:%a:%i", path], timeout=10)
    assert metadata.startswith(b"0:") and b":640:" in metadata
    return digest, metadata


def invocation():
    value = subprocess.check_output(["systemctl", "show", "-p", "InvocationID", "--value",
                                     "zefir-agent.service"], text=True, timeout=10).strip()
    assert len(value) == 32
    return value


def upgrade(info):
    view = info["agent"]
    method = "ssh" if mode == "legacy" else "https"
    assert view["target"] == expected and view["available"] and not view["busy"]
    assert view.get("method") == method and not view.get("blocked"), view.get("blocked")
    request = {"id": node["id"], "version": expected}
    if mode == "legacy":
        ssh = {"host": os.environ["TEST_SSH_HOST"], "port": 2222, "username": os.environ["TEST_SSH_USER"]}
        fingerprint = api("/api/action/fingerprint", ssh)["fingerprint"]
        if not hmac.compare_digest(fingerprint, os.environ["TEST_SSH_FINGERPRINT"]):
            raise RuntimeError("SSH fingerprint mismatch")
        request.update(ssh, fingerprint=fingerprint, privateKey=pathlib.Path("fixture-ssh").read_text())
    api("/api/action/updateAgent", request)
    print(f"Requested {initial} to {expected} via {method} on {arch}", flush=True)


boot_path = pathlib.Path("/proc/sys/kernel/random/boot_id")
boot = boot_path.read_text().strip()
info = check_report(0, initial)
if mode:
    registration = config_identity()
    before = invocation()
    upgrade(info)
    info = check_report(info["last"], expected, updated=True)
    assert downloaded.is_set() == (mode == "https")
    assert config_identity() == registration
    active = invocation()
    if mode == "legacy":
        assert active != before
        assert subprocess.check_output(["/usr/local/bin/zefir-agent", "--version"], text=True).strip() == expected
    else:
        # HTTPS swaps only the unprivileged worker. A full service restart
        # below must resume that signed worker from persistent state.
        assert active == before
    subprocess.run(["sudo", "-n", "systemctl", "restart", "zefir-agent.service"], check=True, timeout=60)
    assert invocation() != active
    info = check_report(max(info["last"], int(time.time())), expected, updated=True)
    assert config_identity() == registration and boot_path.read_text().strip() == boot
    print("Agent update survived a full service restart. Registration, permissions and boot ID unchanged.", flush=True)

stamp = info["last"]
print("Verified counters and systemd service. Restarting test panel only.", flush=True)
subprocess.run(["sudo", "systemctl", "restart", "zefir-hub.service"], check=True)
subprocess.run(["curl", "-fsS", "--retry", "12", "--retry-connrefused", "--retry-delay", "1",
                "http://127.0.0.1:8787/healthz"], check=True)
login()
check_report(stamp, expected, updated=bool(mode))
if mode:
    assert config_identity() == registration and boot_path.read_text().strip() == boot
print("Registration persisted. Agent resumed sending metrics after panel restart.", flush=True)
server.shutdown()
