"""Verify menu actions 3 and 4 against a real previous release on an isolated VM."""

import filecmp
from pathlib import Path
import platform
import subprocess
import time

from menu_smoke import (
    AGENT, BOOT, CERT, CURRENT, FIXTURE, MENU, ORIGIN,
    agent_active, check_runner, identity, menu, panel, pristine,
    registration, require, running,
)


OLD = "v0.4.0"
SOURCE = Path("dist-old")


def main():
    check_runner()
    pristine()
    boot = BOOT.read_text()
    arch = {"x86_64": "amd64", "aarch64": "arm64"}[platform.machine()]
    for directory in (SOURCE, Path("dist")):
        subprocess.run(["sha256sum", "-c", "SHA256SUMS"], cwd=directory, check=True, timeout=30)
    with (SOURCE / "install.sh").open("rb") as installer:
        subprocess.run(["sudo", "-n", "env", *FIXTURE.split(), "bash", "-s", "--", "--from",
                        "file://" + str(SOURCE.resolve())], stdin=installer, check=True, timeout=90)
    hub = running(OLD)
    config = identity()
    with panel() as client:
        code = client.register()
        binary = SOURCE / ("zefir-agent-linux-" + arch)
        subprocess.run(["sudo", "-n", "env", "SSL_CERT_FILE=" + CERT, str(binary), "--install",
                        "--panel", ORIGIN, "--code-stdin"], input=code + "\n", text=True,
                       check=True, timeout=90)
        worker = agent_active(OLD)
        stamp = client.report(OLD)
        original = registration()
        print(f"Installed panel and registered agent {OLD} on {arch}.", flush=True)

        menu((MENU, "3"), (f"Обновить панель с {OLD} до {CURRENT}", "yes"))
        require(running() != hub and identity() == config, "Panel upgrade changed settings or database")
        require(agent_active(OLD) == worker, "Panel upgrade restarted the local agent")
        assets = Path("/opt/zefir-hub")
        require((assets / "agent-version").read_text().strip() == CURRENT, "Stale agent installer version")
        for target in ("amd64", "arm64"):
            name = "zefir-agent-linux-" + target
            require(filecmp.cmp(assets / name, Path("dist") / name, shallow=False), "Stale " + name)
        client.login()
        stamp = client.report(OLD, max(stamp, int(time.time())))
        print("Updated panel and bundled installers. Existing agent kept reporting.", flush=True)

        menu((MENU, "4"), (f"Обновить агент с {OLD} до {CURRENT}", "yes"))
        require(agent_active(CURRENT) != worker, "New agent service was not started")
        require(filecmp.cmp(AGENT, Path("dist/zefir-agent-linux-" + arch), shallow=False),
                "Active agent differs from the release")
        require(registration() == original and identity() == config, "Upgrade changed registration or settings")
        client.report(CURRENT, stamp)
        require(BOOT.read_text() == boot, "VM boot identity changed")
        print("Agent upgraded. Original node ID, settings, boot ID and fresh metrics verified.", flush=True)


if __name__ == "__main__":
    main()
