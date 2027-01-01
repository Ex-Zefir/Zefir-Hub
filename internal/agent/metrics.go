package agent

import (
	"encoding/binary"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
)

func number(s string) uint64 { n, _ := strconv.ParseUint(s, 10, 64); return n }
func decimal(s string) float64 {
	v, _ := strconv.ParseFloat(s, 64)
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return 0
	}
	return v
}

func rounded(f float64) float64 { return math.Round(f*100) / 100 }
func percent(part, whole uint64) float64 {
	if whole == 0 {
		return 0
	}
	return rounded(100 * float64(min(part, whole)) / float64(whole))
}
func diff(n, old uint64) uint64 {
	if n < old {
		return 0
	}
	return n - old
}

type timing struct{ total, idle uint64 }

func cpuTicks(line string) timing {
	line, _, _ = strings.Cut(line, "\n")
	fields := strings.Fields(line)
	var t timing
	// guest and guest_nice are included in user and nice already.
	for i := 1; i <= 8 && i < len(fields); i++ {
		v := number(fields[i])
		t.total += v
		if i == 4 || i == 5 {
			t.idle += v
		}
	}
	return t
}

func (t timing) usage(prev timing) float64 {
	d := diff(t.total, prev.total)
	return percent(diff(d, diff(t.idle, prev.idle)), d)
}

func memory(info string, r *Report) error {
	hasAvail := false
	for line := range strings.SplitSeq(info, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		v := number(f[1]) * 1024
		switch f[0] {
		case "MemTotal:":
			r.MemTotal = v
		case "MemAvailable:":
			r.MemAvail = v
			hasAvail = true
		case "SwapTotal:":
			r.SwapTotal = v
		case "SwapFree:":
			r.SwapFree = v
		}
	}
	if !hasAvail || r.MemTotal == 0 {
		return errors.New("нет MemTotal или MemAvailable в /proc/meminfo")
	}
	return nil
}

func network(devs string) (uint64, uint64) {
	var rx, tx uint64
	for line := range strings.SplitSeq(devs, "\n") {
		name, values, ok := strings.Cut(line, ":")
		name = strings.TrimSpace(name)
		// Avoid counting the host side of Docker bridges a second time.
		if !ok || name == "lo" || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") {
			continue
		}
		fields := strings.Fields(values)
		if len(fields) < 9 {
			continue
		}
		rx += number(fields[0])
		tx += number(fields[8])
	}
	return rx, tx
}

func tcpCount(snmp string) int {
	pos := -1
	for line := range strings.SplitSeq(snmp, "\n") {
		if !strings.HasPrefix(line, "Tcp:") {
			continue
		}
		f := strings.Fields(line)
		if pos > 0 && pos < len(f) {
			return int(number(f[pos]))
		}
		for i, k := range f {
			if k == "CurrEstab" {
				pos = i
			}
		}
	}
	return -1
}

// Linux uapi/linux/tcp.h struct tcp_info. The fixed prefix is shared by
// amd64 and arm64. Use optional fields only when the kernel returned them.
func tcpMetrics(raw []byte) linkStats {
	var link linkStats
	if len(raw) < 72 {
		return link
	}
	if rtt := binary.NativeEndian.Uint32(raw[68:72]); rtt > 0 {
		ms := float64(rtt) / 1000
		link.rtt = &ms
	}
	if len(raw) >= 140 {
		sent := binary.NativeEndian.Uint32(raw[136:140])
		if sent > 0 {
			retrans := binary.NativeEndian.Uint32(raw[100:104])
			pct := percent(uint64(retrans), uint64(sent))
			link.loss = &pct
		}
	}
	return link
}

func ioTicks(stats string) map[string]uint64 {
	ticks := map[string]uint64{}
	for line := range strings.SplitSeq(stats, "\n") {
		f := strings.Fields(line)
		// Field 10 of /proc/diskstats follows major, minor and the name.
		if len(f) >= 13 {
			ticks[f[0]+":"+f[1]] = number(f[12])
		}
	}
	return ticks
}

type mount struct{ dev, path string }

func mounts(raw string) []mount {
	var mounts []mount
	seen := map[string]bool{}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")
	for line := range strings.SplitSeq(raw, "\n") {
		head, tail, ok := strings.Cut(line, " - ")
		f := strings.Fields(head)
		fs := strings.Fields(tail)
		if !ok || len(f) < 5 || len(fs) < 2 {
			continue
		}
		dir := unescape.Replace(f[4])
		if dir != "/" && (!strings.HasPrefix(fs[1], "/dev/") || strings.HasPrefix(fs[1], "/dev/loop") || strings.HasPrefix(dir, "/var/lib/docker/")) {
			continue
		}
		if !strings.HasPrefix(dir, "/") || seen[f[2]] {
			continue
		}
		seen[f[2]] = true
		mounts = append(mounts, mount{f[2], dir})
		if len(mounts) >= 64 {
			break
		}
	}
	return mounts
}

func busy(prev, cur map[string]uint64, dev string, elapsed float64) float64 {
	old, ok := prev[dev]
	now, ok2 := cur[dev]
	if !ok || !ok2 || elapsed <= 0 || now < old {
		return -1
	}
	return rounded(min(100, float64(now-old)/(elapsed*10)))
}

// Reject pattern expansion and flags even though systemctl is called
// directly without a shell.
var serviceName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.@:-]{0,119}$`)
var dockerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
var dockerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func selected(names []string, pattern *regexp.Regexp) []string {
	seen := map[string]bool{}
	var result []string
	for _, s := range names {
		if pattern.MatchString(s) && !seen[s] {
			result = append(result, s)
			seen[s] = true
			if len(result) >= 64 {
				break
			}
		}
	}
	return result
}

func parseUnits(output string) map[string]map[string]string {
	units := map[string]map[string]string{}
	for block := range strings.SplitSeq(output, "\n\n") {
		props := map[string]string{}
		for line := range strings.SplitSeq(block, "\n") {
			key, value, ok := strings.Cut(line, "=")
			if ok {
				props[key] = value
			}
		}
		if n := props["Id"]; n != "" {
			units[n] = props
		}
		for _, n := range strings.Fields(props["Names"]) {
			units[n] = props
		}
	}
	return units
}

func serviceState(props map[string]string) string {
	switch props["ActiveState"] {
	case "active", "reloading":
		return "running"
	case "failed", "inactive":
		return "stopped"
	}
	return "unknown"
}
