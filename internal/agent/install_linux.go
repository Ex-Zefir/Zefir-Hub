//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	account        = "zefir-agent"
	binaryPath     = "/usr/local/bin/zefir-agent"
	stateDir       = "/var/lib/zefir-agent"
	unitDir        = "/etc/systemd/system/"
	observerSocket = "/run/zefir-agent-observer.sock"
	rebootSocket   = "/run/zefir-agent-reboot.sock"
)

// Neither the HTTPS client nor any collector runs as root. The optional
// reboot broker and the fixed Docker observer are short-lived local helpers.
const serviceUnit = `[Unit]
Description=Zefir Hub host agent
After=network-online.target
Wants=network-online.target

[Service]
Type=exec
ExecStart=/usr/local/bin/zefir-agent --config /etc/zefir-agent/config.json
User=zefir-agent
Group=zefir-agent
StateDirectory=zefir-agent
StateDirectoryMode=0700
UMask=0077
Restart=on-failure
RestartSec=10
NoNewPrivileges=yes
CapabilityBoundingSet=
PrivateTmp=yes
PrivateDevices=yes
ProtectHome=read-only
ProtectSystem=strict
ProtectKernelModules=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
RestrictSUIDSGID=yes
LockPersonality=yes

[Install]
WantedBy=multi-user.target
`

func unitsForInstall(reboot bool) map[string]string {
	files := map[string]string{"zefir-agent.service": serviceUnit}
	helpers := map[string]string{"observer": observerSocket}
	if reboot {
		helpers["reboot"] = rebootSocket
	}
	if _, err := os.Lstat(controlFile); err == nil {
		helpers["control"] = controlSocket
	}
	for role, addr := range helpers {
		name := "zefir-agent-" + role
		// logind checks CAP_SYS_BOOT for reboot requests. This capability is
		// never granted to the networked collector or the Docker observer.
		caps := ""
		if role == "reboot" {
			caps = "CAP_SYS_BOOT"
		}
		files[name+".socket"] = fmt.Sprintf(`[Unit]
Description=Zefir local %s socket

[Socket]
ListenStream=%s
Accept=yes
SocketUser=zefir-agent
SocketGroup=zefir-agent
SocketMode=0600
MaxConnections=4
RemoveOnStop=yes

[Install]
WantedBy=sockets.target
`, role, addr)
		files[name+"@.service"] = fmt.Sprintf(`[Unit]
Description=Zefir local %s helper

[Service]
ExecStart=/usr/local/bin/zefir-agent --local-%s
StandardInput=socket
StandardOutput=socket
StandardError=journal
RuntimeMaxSec=8
PrivateTmp=yes
PrivateDevices=yes
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
CapabilityBoundingSet=%s
RestrictAddressFamilies=AF_UNIX
RestrictSUIDSGID=yes
LockPersonality=yes
`, role, role, caps)
		if role == "control" {
			files[name+"@.service"] = strings.Replace(files[name+"@.service"], "RuntimeMaxSec=8", "RuntimeMaxSec=35", 1)
		}
	}
	return files
}

func syncDir(dir *os.File) error { return dir.Sync() }

func localCommand(path string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", path, strings.Join(args, " "), err)
	}
	return nil
}

func serviceGroup() (int, error) {
	u, err := user.Lookup(account)
	if err != nil {
		var absent user.UnknownUserError
		if !errors.As(err, &absent) {
			return 0, err
		}
		if err := localCommand("/usr/sbin/useradd", "--system", "--user-group", "--no-create-home", "--home-dir", stateDir, "--shell", "/usr/sbin/nologin", account); err != nil {
			return 0, err
		}
		u, err = user.Lookup(account)
		if err != nil {
			return 0, err
		}
	}
	g, err := user.LookupGroup(account)
	if err != nil {
		return 0, err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil || gid <= 0 || u.Uid == "0" || u.HomeDir != stateDir || u.Gid != g.Gid {
		return 0, errors.New("уже существует несовместимая учётная запись zefir-agent")
	}
	gids, err := u.GroupIds()
	if err != nil {
		return 0, err
	}
	for _, other := range gids {
		if other != u.Gid {
			return 0, errors.New("пользователь zefir-agent не должен состоять в других группах")
		}
	}
	return gid, nil
}

func lock(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("агент уже запущен или установка выполняется")
	}
	return f, nil
}

func setup(panel, code string, reboot bool) error {
	if os.Geteuid() != 0 {
		return errors.New("для установки нужны права root")
	}
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("нужна работающая systemd")
	}
	image, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		return err
	}
	dir := filepath.Dir(configPath)
	if err = os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Sys().(*syscall.Stat_t).Uid != 0 || st.Mode().Perm()&0022 != 0 {
		return errors.New("небезопасный каталог /etc/zefir-agent")
	}
	guard, err := lock(dir)
	if err != nil {
		return err
	}
	defer guard.Close()
	if _, err = os.Lstat(configPath); !errors.Is(err, os.ErrNotExist) {
		return errors.New("агент уже зарегистрирован, конфигурация не заменена")
	}
	gid, err := serviceGroup()
	if err != nil {
		return err
	}
	if err = os.Chown(dir, 0, gid); err != nil {
		return err
	}
	if err = os.Chmod(dir, 0750); err != nil {
		return err
	}
	hostname, err := os.Hostname()
	if err != nil {
		return err
	}
	req := EnrollRequest{Code: code, Hostname: hostname, BootID: bootID(), Arch: runtime.GOARCH, Version: Version, AllowReboot: reboot}
	if req.BootID == "" {
		return errors.New("не удалось определить boot ID")
	}
	// The installer is often run under umask 077. New executable-path
	// directories must remain traversable by the unprivileged service.
	mask := syscall.Umask(0022)
	err = os.MkdirAll(filepath.Dir(binaryPath), 0755)
	syscall.Umask(mask)
	if err != nil {
		return err
	}
	if err = atomicWrite(binaryPath, image, 0755, 0); err != nil {
		return err
	}
	for name, content := range unitsForInstall(reboot) {
		if err = atomicWrite(unitDir+name, []byte(content), 0644, 0); err != nil {
			return err
		}
	}
	if err = localCommand("/usr/bin/systemctl", "daemon-reload"); err != nil {
		return err
	}
	if !reboot {
		if _, statErr := os.Stat(unitDir + "zefir-agent-reboot.socket"); statErr == nil {
			if err = localCommand("/usr/bin/systemctl", "disable", "--now", "zefir-agent-reboot.socket"); err != nil {
				return err
			}
		}
	}
	c := config{Panel: panel, AllowReboot: reboot}
	api := newEndpoint(panel, "")
	if err = api.post(context.Background(), EnrollPath, req, &c.EnrollResponse); err != nil {
		return err
	}
	if !safeString(c.ID) || !safeString(c.Token) {
		return errors.New("неполный ответ регистрации")
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err = atomicWrite(configPath, data, 0640, gid); err != nil {
		return err
	}
	args := []string{"enable", "--now", "zefir-agent-observer.socket"}
	if reboot {
		args = append(args, "zefir-agent-reboot.socket")
	}
	args = append(args, "zefir-agent.service")
	if err = localCommand("/usr/bin/systemctl", args...); err != nil {
		return err
	}
	return localCommand("/usr/bin/systemctl", "is-active", "--quiet", "zefir-agent.service")
}
