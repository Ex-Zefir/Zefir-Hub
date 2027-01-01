package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const controlFile = "/etc/zefir-agent/control.allow"
const controlSocket = "/run/zefir-agent-control.sock"

var unitControl = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.@:-]{0,112}[.]service$")
var noControl = errors.New("управление этой службой не разрешено на VPS")

func validTarget(t string) bool {
	kind, name, _ := strings.Cut(t, ":")
	return kind == "systemd" && unitControl.MatchString(name) && !strings.HasPrefix(name, "zefir-") || kind == "docker" && dockerName.MatchString(name)
}
func rootSafe(p string, dir bool) bool {
	s, e := os.Lstat(p)
	return e == nil && s.Sys().(*syscall.Stat_t).Uid == 0 && s.Mode().Perm()&0022 == 0 && (dir && s.IsDir() || !dir && s.Mode().IsRegular())
}

// Only the local administrator can replace the list. An empty list revokes all access.
func configureControl(targets []string) error {
	if os.Geteuid() != 0 || !rootSafe("/etc/zefir-agent", true) || !rootSafe(configPath, false) || !rootSafe(binaryPath, false) || len(targets) > 64 {
		return noControl
	}
	for _, t := range targets {
		if !validTarget(t) {
			return noControl
		}
	}
	if err := atomicWrite(controlFile, []byte(strings.Join(targets, "\n")+"\n"), 0600, 0); err != nil {
		return err
	}
	const socket = "zefir-agent-control.socket"
	if len(targets) == 0 {
		if _, e := os.Stat(unitDir + socket); os.IsNotExist(e) {
			return nil
		}
		return localCommand("/usr/bin/systemctl", "disable", "--now", socket)
	}
	units := unitsForInstall(false)
	for _, key := range []string{socket, "zefir-agent-control@.service"} {
		if units[key] == "" {
			return noControl
		}
		if e := atomicWrite(unitDir+key, []byte(units[key]), 0644, 0); e != nil {
			return e
		}
	}
	if e := localCommand("/usr/bin/systemctl", "daemon-reload"); e != nil {
		return e
	}
	return localCommand("/usr/bin/systemctl", "enable", "--now", socket)
}
func permitted(c Control, boot string, t int64, allow []string) bool {
	return boot != "" && c.Boot == boot && validJob.MatchString(c.ID) && c.Expires > t && c.Expires <= t+60 && validTarget(c.Target) && slices.Contains(allow, c.Target) && slices.Contains([]string{"start", "stop", "restart"}, c.Op)
}
func controlHelper() error {
	var c Control
	if !rootSafe("/etc/zefir-agent", true) || !rootSafe(controlFile, false) || json.NewDecoder(io.LimitReader(os.Stdin, 2048)).Decode(&c) != nil {
		return noControl
	}
	raw, e := os.ReadFile(controlFile)
	if e != nil || !permitted(c, bootID(), time.Now().Unix(), strings.Fields(string(raw))) {
		return noControl
	}
	kind, name, _ := strings.Cut(c.Target, ":")
	if kind == "systemd" {
		e = localCommand("/usr/bin/systemctl", "--no-ask-password", c.Op, "--", name)
	} else {
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", "/run/docker.sock")
		}}
		defer tr.CloseIdleConnections()
		client := http.Client{Transport: tr, Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		// Resolve the exact Docker name, never a partial ID.
		resp, err := client.Get("http://localhost/containers/json?all=1")
		if err != nil {
			return err
		}
		var rows []struct {
			ID    string
			Names []string
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&rows)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			return noControl
		}
		id := ""
		for _, row := range rows {
			if slices.Contains(row.Names, "/"+name) && dockerID.MatchString(row.ID) {
				id = row.ID
			}
		}
		if id == "" || time.Now().Unix() >= c.Expires {
			return noControl
		}
		resp, err = client.Post("http://localhost/containers/"+id+"/"+c.Op, "application/json", nil)
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != 204 && !(resp.StatusCode == 304 && c.Op != "restart") {
			return noControl
		}
	}
	if e != nil {
		return e
	}
	_, e = io.WriteString(os.Stdout, "OK\n")
	return e
}
func requestControl(ctx context.Context, c *Control) bool {
	var d net.Dialer
	conn, e := d.DialContext(ctx, "unix", controlSocket)
	if e != nil {
		return false
	}
	defer conn.Close()
	if conn.SetDeadline(time.Now().Add(34*time.Second)) != nil || json.NewEncoder(conn).Encode(c) != nil {
		return false
	}
	var reply [3]byte
	_, e = io.ReadFull(conn, reply[:])
	return e == nil && string(reply[:]) == "OK\n"
}
