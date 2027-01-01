//go:build linux

package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func linkInfo(conn net.Conn) linkStats {
	if c, ok := conn.(*tls.Conn); ok {
		conn = c.NetConn()
	}
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return linkStats{}
	}
	sc, err := tcp.SyscallConn()
	if err != nil {
		return linkStats{}
	}
	var link linkStats
	_ = sc.Control(func(fd uintptr) {
		var buf [256]byte
		n := uint32(len(buf))
		_, _, errno := syscall.Syscall6(syscall.SYS_GETSOCKOPT, fd, syscall.IPPROTO_TCP, syscall.TCP_INFO, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)), 0)
		if errno == 0 && n <= uint32(len(buf)) {
			link = tcpMetrics(buf[:n])
		}
	})
	return link
}

func textFile(path string) string {
	data, _ := os.ReadFile(path)
	return strings.TrimSpace(string(data))
}
func bootID() string { return textFile("/proc/sys/kernel/random/boot_id") }

type sample struct {
	at       time.Time
	cpu      timing
	rx, tx   uint64
	disk     map[string]uint64
	services map[string]uint64
}

func snapshot() sample {
	rx, tx := network(textFile("/proc/net/dev"))
	return sample{at: time.Now(), cpu: cpuTicks(textFile("/proc/stat")), rx: rx, tx: tx, disk: ioTicks(textFile("/proc/diskstats")), services: map[string]uint64{}}
}

func collect(ctx context.Context, c config, d Directive, link linkStats, prev *sample) (Report, error) {
	hostname, _ := os.Hostname()
	now := snapshot()
	elapsed := now.at.Sub(prev.at).Seconds()
	load := strings.Fields(textFile("/proc/loadavg"))
	up := strings.Fields(textFile("/proc/uptime"))
	r := Report{ID: c.ID, Hostname: hostname, BootID: bootID(), Version: Version, Arch: runtime.GOARCH, AllowReboot: c.AllowReboot,
		RX: now.rx, TX: now.tx, CPU: now.cpu.usage(prev.cpu), Connections: tcpCount(textFile("/proc/net/snmp")),
		LatencyMS: link.rtt, LossPct: link.loss, Disks: []Disk{}, Services: []Service{}}
	if r.BootID == "" || len(load) < 3 || len(up) < 1 || now.cpu.total == 0 || elapsed <= 0 {
		return Report{}, errors.New("не удалось прочитать системные показатели /proc")
	}
	if err := memory(textFile("/proc/meminfo"), &r); err != nil {
		return Report{}, err
	}
	r.Load1 = decimal(load[0])
	r.Load5 = decimal(load[1])
	r.Load15 = decimal(load[2])
	r.Uptime = uint64(decimal(up[0]))
	r.RXRate = rounded(float64(diff(now.rx, prev.rx)) / elapsed)
	r.TXRate = rounded(float64(diff(now.tx, prev.tx)) / elapsed)
	for _, m := range mounts(textFile("/proc/self/mountinfo")) {
		var st syscall.Statfs_t
		if syscall.Statfs(m.path, &st) != nil || st.Blocks == 0 || st.Bsize <= 0 {
			continue
		}
		r.Disks = append(r.Disks, Disk{Mount: m.path, Total: st.Blocks * uint64(st.Bsize), Free: st.Bavail * uint64(st.Bsize), Inodes: st.Files, InodesFree: st.Ffree, Busy: busy(prev.disk, now.disk, m.dev, elapsed)})
	}
	// Both collectors share one timeout and never take an executable or
	// option from the remote directive.
	ctx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()
	r.Services = append(r.Services, units(ctx, selected(d.Units, serviceName), &now)...)
	r.Services = append(r.Services, containers(ctx, selected(d.Containers, dockerName), &now)...)
	for i, svc := range r.Services {
		k := svc.Kind + ":" + svc.Name
		old, ok := prev.services[k]
		v, ok2 := now.services[k]
		if ok && ok2 && v >= old {
			r.Services[i].CPU = rounded(float64(v-old) / 1e7 / elapsed)
		}
	}
	*prev = now
	return r, nil
}

func units(ctx context.Context, names []string, s *sample) []Service {
	if len(names) == 0 {
		return nil
	}
	args := []string{"show", "--no-pager", "--property=Id,Names,ActiveState,CPUUsageNSec,MemoryCurrent", "--"}
	for _, name := range names {
		args = append(args, strings.TrimSuffix(name, ".service")+".service")
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/systemctl", args...)
	cmd.Env = []string{"LC_ALL=C", "SYSTEMD_COLORS=0"}
	raw, _ := cmd.Output()
	props := parseUnits(string(raw))
	result := make([]Service, 0, len(names))
	for _, name := range names {
		p := props[strings.TrimSuffix(name, ".service")+".service"]
		service := Service{Name: name, Kind: "systemd", State: serviceState(p), CPU: -1}
		if service.State == "running" {
			if n := p["CPUUsageNSec"]; n != "" && n != "[not set]" && n != "18446744073709551615" {
				s.services["systemd:"+name] = number(n)
			}
			if m := number(p["MemoryCurrent"]); m != ^uint64(0) {
				service.Memory = m
			}
		}
		result = append(result, service)
	}
	return result
}

type containerInfo struct{ ID, Name, State string }

func readDocker(ctx context.Context) []containerInfo {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", observerSocket)
	if err != nil {
		return nil
	}
	defer c.Close()
	until, _ := ctx.Deadline()
	_ = c.SetDeadline(until)
	var list []containerInfo
	if json.NewDecoder(io.LimitReader(c, 1<<20)).Decode(&list) != nil {
		return nil
	}
	return list
}

func containers(ctx context.Context, names []string, s *sample) []Service {
	if len(names) == 0 {
		return nil
	}
	list := readDocker(ctx)
	result := make([]Service, 0, len(names))
	for _, name := range names {
		svc := Service{Name: name, Kind: "docker", State: "unknown", CPU: -1}
		if list != nil {
			svc.State = "stopped"
		}
		for _, v := range list {
			if !dockerID.MatchString(v.ID) || (v.Name != name && v.ID != name) {
				continue
			}
			if v.State != "running" {
				break
			}
			svc.State = "running"
			for _, dir := range []string{"/sys/fs/cgroup/system.slice/docker-" + v.ID + ".scope", "/sys/fs/cgroup/docker/" + v.ID} {
				stat := textFile(filepath.Join(dir, "cpu.stat"))
				if stat == "" {
					continue
				}
				for line := range strings.SplitSeq(stat, "\n") {
					if val, ok := strings.CutPrefix(line, "usage_usec "); ok {
						s.services["docker:"+name] = number(val) * 1000
					}
				}
				svc.Memory = number(textFile(filepath.Join(dir, "memory.current")))
				break
			}
			break
		}
		result = append(result, svc)
	}
	return result
}
