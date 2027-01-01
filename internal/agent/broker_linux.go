//go:build linux

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func helper(mode string) error {
	// The local helpers accept connections only from the agent's service
	// account via their systemd sockets. Neither opens a listening TCP port.
	cred, err := syscall.GetsockoptUcred(int(os.Stdin.Fd()), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	if err != nil || os.Geteuid() != 0 || cred.Uid == 0 {
		return errors.New("требуется локальный сокет службы")
	}
	u, err := user.Lookup(account)
	if err != nil || strconv.Itoa(int(cred.Uid)) != u.Uid {
		return errors.New("неверный пользователь службы")
	}
	switch mode {
	case "--local-control":
		return controlHelper()
	case "--local-observer":
		return dockerSnapshot()
	case "--local-reboot":
		c, err := loadConfig(configPath)
		if err != nil || !c.AllowReboot {
			return errors.New("перезагрузка запрещена локальными настройками")
		}
		var job Reboot
		if json.NewDecoder(io.LimitReader(os.Stdin, 2048)).Decode(&job) != nil || !live(&job, bootID(), time.Now().Unix()) {
			return errors.New("недействительная команда")
		}
		// Fixed executable and arguments. Never interpolate JSON into argv.
		if err = localCommand("/usr/bin/systemctl", "--no-ask-password", "--no-block", "reboot"); err != nil {
			return err
		}
		_, err = io.WriteString(os.Stdout, "OK\n")
		return err
	}
	return errors.New("неизвестный режим")
}

func requestReboot(ctx context.Context, job *Reboot) error {
	var dial net.Dialer
	c, err := dial.DialContext(ctx, "unix", rebootSocket)
	if err != nil {
		return err
	}
	defer c.Close()
	if err = c.SetDeadline(time.Now().Add(7 * time.Second)); err != nil {
		return err
	}
	if err = json.NewEncoder(c).Encode(job); err != nil {
		return err
	}
	var reply [3]byte
	if _, err = io.ReadFull(c, reply[:]); err != nil || string(reply[:]) != "OK\n" {
		return errors.New("служба не подтвердила перезагрузку")
	}
	return nil
}

func dockerSnapshot() error {
	// Never give the network agent Docker socket access. This helper
	// accepts no parameters and exports only IDs, names and states.
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", "/run/docker.sock")
	}}
	client := http.Client{Transport: tr, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get("http://localhost/containers/json?all=1")
	if err != nil {
		return errors.New("Docker недоступен")
	}
	defer resp.Body.Close()
	var rows []struct {
		ID    string `json:"Id"`
		Names []string
		State string
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&rows) != nil || rows == nil {
		return errors.New("не удалось прочитать состояние Docker")
	}
	out := make([]containerInfo, 0, len(rows))
	for _, row := range rows {
		if !dockerID.MatchString(row.ID) {
			continue
		}
		for _, raw := range row.Names {
			name := strings.TrimPrefix(raw, "/")
			if dockerName.MatchString(name) {
				out = append(out, containerInfo{row.ID, name, row.State})
			}
		}
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}
