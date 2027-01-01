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
expected = "v0.1.0"


class LocalTLS(BaseHTTPRequestHandler):
    def forward(self):
        upstream = http.client.HTTPConnection("127.0.0.1", 8787, timeout=8)
        try:
            body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
            upstream.request(self.command, self.path, body, dict(self.headers))
            response = upstream.getresponse()
            self.send_response(response.status)
            for name in ("Content-Type", "Set-Cookie"):
                if response.getheader(name):
                    self.send_header(name, response.getheader(name))
            self.end_headers()
            self.wfile.write(response.read())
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
    conn = http.client.HTTPSConnection("127.0.0.1", 18443, context=client, timeout=8)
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
api("/api/action/settings", {"interval": 5})
node = api("/api/action/newNode", {"name": "CI"})
api("/api/action/node", {"id": node["id"], "name": "CI", "day": 1, "units": ["zefir-hub.service"]})
subprocess.run(["curl", "-fsS", "--cacert", cert, origin + "/downloads/" + os.environ["TARGET_ARCH"],
                "-o", "test-agent"], check=True)
binary = pathlib.Path("test-agent")
assert binary.read_bytes() == pathlib.Path("/opt/zefir-hub/zefir-agent-linux-" + os.environ["TARGET_ARCH"]).read_bytes()
binary.chmod(0o700)
subprocess.run(["sudo", "env", "SSL_CERT_FILE=" + cert, "./test-agent", "--install",
                "--panel", origin, "--code-stdin"], input=node["code"] + "\n", text=True,
               check=True, timeout=80)
print("Agent enrolled over HTTPS", flush=True)


def check_report(after):
    for _ in range(45):
        info = api("/api/action/state", {})["nodes"][0]
        report = info["report"]
        if info["last"] > after and report.get("services"):
            assert info["id"] == node["id"]
            assert report["memTotal"] > 0 and report["uptime"] > 0
            assert report["version"] == expected and report["arch"] == os.environ["TARGET_ARCH"]
            assert not report["allowReboot"]
            assert report["services"][0]["state"] == "running", report["services"][0]["state"]
            return info["last"]
        time.sleep(1)
    raise RuntimeError("No current report with the monitored systemd service")


stamp = check_report(0)
print("Verified counters and systemd service. Restarting test panel only.", flush=True)
subprocess.run(["sudo", "systemctl", "restart", "zefir-hub.service"], check=True)
subprocess.run(["curl", "-fsS", "--retry", "12", "--retry-connrefused", "--retry-delay", "1",
                "http://127.0.0.1:8787/healthz"], check=True)
login()
check_report(stamp)
print("Registration persisted. Agent resumed sending metrics after panel restart.", flush=True)
server.shutdown()
