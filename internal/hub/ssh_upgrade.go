package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var legacyNodeID = regexp.MustCompile(`^[A-Za-z0-9_-]{12}$`)
var legacyTarget = regexp.MustCompile(`^v[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$`)

// upgradeViaSSH is only for the first transition from v0.1.0. The caller
// verifies the release signature and confirms a fresh, authenticated report
// of the target version from this node. Never hold Hub.mu while waiting.
func upgradeViaSSH(ctx context.Context, r sshInput, nodeID, arch, version string, binary []byte, confirmed func() bool) error {
	if err := normalizeSSH(&r); err != nil {
		return err
	}
	if r.Fingerprint == "" {
		return errors.New("сверьте SHA256 ключа сервера")
	}
	if !legacyNodeID.MatchString(nodeID) || !legacyTarget.MatchString(version) || version == "v0.1.0" || (arch != "amd64" && arch != "arm64") || len(binary) == 0 || confirmed == nil {
		return bad
	}
	c, _, err := connect(ctx, r, true)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	return upgradeSessions(ctx, sshRunner(c), r.Username, nodeID, arch, version, binary, confirmed, 30*time.Second)
}

func upgradeSessions(ctx context.Context, run sshRun, user, nodeID, arch, version string, binary []byte, confirmed func() bool, wait time.Duration) error {
	root := ""
	if user != "root" {
		root = "sudo -n "
	}
	cpu, err := run("test -d /run/systemd/system && "+root+"true && uname -m", nil)
	if err != nil {
		return errors.New("требуется Linux с systemd и root или sudo без пароля")
	}
	if map[string]string{"x86_64": "amd64", "arm64": "arm64", "aarch64": "arm64"}[cpu] != arch {
		return errors.New("архитектура VPS не совпадает с отчётом агента")
	}
	// Each attempt has a private staging directory. A stale acknowledgment
	// can never commit another attempt, even if an SSH connection is lost.
	nonce := token()[:24]
	digest := fmt.Sprintf("%x", sha256.Sum256(binary))
	cmd := func(script string, args ...string) string {
		quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\"'\"'") + "'" }
		line := root + "/bin/bash -c " + quote(upgradePrelude+script) + " -- " + quote(nonce)
		for _, v := range args {
			line += " " + quote(v)
		}
		return line
	}
	stage := cmd(upgradeStage, nodeID, arch, version, digest)
	if _, err := run(stage, bytes.NewReader(binary)); err != nil {
		return errors.New("переход не подтверждён. Проверьте ID агента v0.1.0, права, systemd и связь с VPS. Без подтверждения задача на VPS вернёт прежний файл")
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	poll := time.NewTicker(500 * time.Millisecond)
	defer poll.Stop()
	for {
		if ctx.Err() != nil {
			return errors.New("связь прервана. Задача на VPS вернёт прежнюю версию без подтверждения")
		}
		if confirmed() {
			if _, err := run(cmd(upgradeDecision, "accept", digest), nil); err != nil {
				return errors.New("агент прислал отчёт, но сохранение обновления не подтверждено. Проверьте версию на VPS")
			}
			return nil
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			return errors.New("проверка прервана. Задача на VPS вернёт прежнюю версию без подтверждения")
		case <-deadline.C:
			if _, err := run(cmd(upgradeDecision, "reject", digest), nil); err != nil {
				return errors.New("новый агент не прислал отчёт, автоматический откат не подтверждён. Проверьте службу на VPS")
			}
			return errors.New("новый агент не прислал отчёт. Восстановлен агент v0.1.0")
		}
	}
}

// The signed executable checks the local config without returning its
// contents over SSH. The old executable, config and unit files are never
// edited. Both names in the atomic rename live on the same filesystem.
const upgradePrelude = `
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
umask 077
bin=/usr/local/bin/zefir-agent
cfg=/etc/zefir-agent/config.json
d=/usr/local/bin/.zefir-upgrade-$1
unit=zefir-agent.service
trusted() {
    [[ ! -L "$1" && $(stat -c %u -- "$1") == 0 ]]
    local mode
    mode=$(stat -c %a -- "$1")
    (( (8#$mode & 0022) == 0 ))
}
for f in /usr/local /usr/local/bin /etc/zefir-agent "$cfg" "$bin"; do trusted "$f"; done
[[ -f "$cfg" && -f "$bin" && -x "$bin" ]]
cleanup() {
    rm -f -- "$d/new" "$d/worker" "$d/ready" "$d/accept" "$d/reject"
    rmdir -- "$d"
}
`

const upgradeStage = `
command -v systemd-run flock sha256sum timeout >/dev/null
mkdir -m 0700 -- "$d"
trap cleanup EXIT
cat > "$d/new"
[[ $(sha256sum --binary -- "$d/new") == "$5 *$d/new" ]]
chown 0:0 "$d/new"
chmod 0755 "$d/new"
[[ $("$d/new" --version) == "$4" ]]
"$d/new" --check-id "$2"
[[ $("$bin" --version) == v0.1.0 ]]
cat > "$d/worker" <<'ZEFIR_WORKER'
` + upgradePrelude + upgradeWorker + `
ZEFIR_WORKER
# The worker owns the staged files from this point. Loss of SSH cannot
# remove the backup or interrupt the worker's local confirmation deadline.
trap - EXIT
if ! systemd-run --quiet --collect --unit="zefir-agent-upgrade-$1" /bin/bash "$d/worker" "$@"; then
    cleanup
    exit 1
fi
for ((i=0; i<300; i++)); do
    [[ -d "$d" ]] || exit 1
    if [[ -f "$d/ready" ]]; then exit 0; fi
    sleep 0.1
done
exit 1
`

const upgradeWorker = `
restore() {
    trap - EXIT HUP TERM INT
    if [[ -f "$d/old" ]]; then
        if [[ "$bin" -ef "$d/old" ]]; then
            rm -f -- "$d/old"
        else
            mv -Tf -- "$d/old" "$bin"
            timeout 20 systemctl restart "$unit"
        fi
    fi
    cleanup
}
trap restore EXIT
trap 'exit 1' HUP TERM INT
exec 9</etc/zefir-agent
flock -n 9
case "$(uname -m):$3" in
    x86_64:amd64|arm64:arm64|aarch64:arm64) ;;
    *) exit 1 ;;
esac
[[ $(sha256sum --binary -- "$d/new") == "$5 *$d/new" ]]
"$d/new" --check-id "$2"
[[ $("$bin" --version) == v0.1.0 ]]
ln -- "$bin" "$d/old"
mv -Tf -- "$d/new" "$bin"
timeout 20 systemctl restart "$unit"
systemctl is-active --quiet "$unit"
: > "$d/ready"
for ((i=0; i<45; i++)); do
    [[ ! -f "$d/reject" ]] || exit 1
    if [[ -f "$d/accept" ]]; then
        systemctl is-active --quiet "$unit"
        [[ $(sha256sum --binary -- "$bin") == "$5 *$bin" ]]
        rm -- "$d/old"
        exit 0
    fi
    sleep 1
done
exit 1
`

const upgradeDecision = `
[[ -d "$d" && -f "$d/ready" ]]
trusted "$d"
case "$2" in
    accept|reject) : > "$d/$2" ;;
    *) exit 1 ;;
esac
for ((i=0; i<250; i++)); do
    if [[ ! -d "$d" ]]; then
        systemctl is-active --quiet "$unit"
        if [[ "$2" == accept ]]; then
            [[ $(sha256sum --binary -- "$bin") == "$3 *$bin" ]]
        else
            [[ $("$bin" --version) == v0.1.0 ]]
        fi
        exit 0
    fi
    sleep 0.1
done
exit 1
`
