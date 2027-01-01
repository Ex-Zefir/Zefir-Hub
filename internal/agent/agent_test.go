package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCredentialInput(t *testing.T) {
	for _, bad := range []string{"http://example.org", "https://u:pw@example.org", "https://host/foo?token=123", "https://host/#x", "https://host/%2e%2e", "https://"} {
		if _, err := panelURL(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if got, err := panelURL("https://example.org:443/panel/"); err != nil || got != "https://example.org:443/panel" {
		t.Fatal(got, err)
	}
	if got, err := readCode(strings.NewReader("one_time-123\r\nignore second line")); err != nil || got != "one_time-123" {
		t.Fatal(got, err)
	}
	for _, raw := range []string{"", "\n", "a b", "a\x00b", strings.Repeat("X", 1025)} {
		if _, err := readCode(strings.NewReader(raw)); err == nil {
			t.Errorf("invalid code accepted")
		}
	}
	if Run([]string{"--install", "--panel", "http://example.org", "--code", "test"}) == nil {
		t.Fatal("plaintext enrollment")
	}
	if Run([]string{"--code-stdin", "--code", "x", "--install", "--panel", "https://example.org"}) == nil {
		t.Fatal("duplicate code source")
	}
	if Run([]string{"--allow-reboot"}) == nil {
		t.Fatal("runtime permission bypass")
	}
}

func TestResourceMetrics(t *testing.T) {
	prev := cpuTicks("cpu  100 0 0 500 0 0 0 0 0 0\ncpu0 0")
	cur := cpuTicks("cpu  120 0 10 565 5 0 0 0 1 4")
	if got := cur.usage(prev); got != 30 {
		t.Errorf("CPU = %v", got)
	}
	var r Report
	if err := memory("MemTotal: 1048576 kB\nMemAvailable: 524288 kB\nSwapTotal: 1024 kB\nSwapFree: 1 kB", &r); err != nil || r.MemTotal != 1<<30 || r.MemAvail != 1<<29 || r.SwapTotal != 1<<20 || r.SwapFree != 1024 {
		t.Fatal(r, err)
	}
	if memory("MemTotal: 12345 kB", &r) == nil {
		t.Fatal("missing mem available")
	}
	rx, tx := network("eth0: 1024 0 0 0 0 0 0 0 2048\n lo: 99 0 0 0 0 0 0 0 44\nveth002: 77 0 0 0 0 0 0 0 33\neth1: 22 0 0 0 0 0 0 0 44")
	if rx != 1046 || tx != 2092 {
		t.Fatal(rx, tx)
	}
	if tcpCount("Ip: 5\nTcp: A B CurrEstab D\nTcp: 1 2 17 4") != 17 {
		t.Fatal("wrong connection count")
	}
	b := make([]byte, 192)
	binary.NativeEndian.PutUint32(b[68:], 32710)
	binary.NativeEndian.PutUint32(b[100:], 3)
	binary.NativeEndian.PutUint32(b[136:], 200)
	l := tcpMetrics(b)
	if l.rtt == nil || *l.rtt != 32.71 || l.loss == nil || *l.loss != 1.5 {
		t.Fatal("TCP_INFO decode")
	}
	if tcpMetrics(nil).rtt != nil || tcpMetrics(b[:100]).loss != nil {
		t.Fatal("must not invent TCP_INFO values")
	}
}

func TestStorageMetrics(t *testing.T) {
	ms := mounts("1 2 8:1 / / rw - ext4 /dev/sda1 rw\n2 1 8:1 /home /mnt/bind rw - ext4 /dev/sda1 rw\n3 1 0:34 / /tmp rw - tmpfs tmpfs rw\n4 1 253:0 / /mnt/space\\040here rw - xfs /dev/dm-0 rw")
	if !reflect.DeepEqual(ms, []mount{{"8:1", "/"}, {"253:0", "/mnt/space here"}}) {
		t.Fatal(ms)
	}
	curr := ioTicks("  8  1 sda1 12 23 34 45 56 67 78 89 0 412 900")
	if curr["8:1"] != 412 || busy(map[string]uint64{"8:1": 12}, curr, "8:1", 2) != 20 {
		t.Fatal(curr)
	}
	if busy(nil, curr, "8:1", 2) != -1 {
		t.Fatal("unknown IO time")
	}
}

func TestServiceSelector(t *testing.T) {
	names := selected([]string{"nginx", "-x", "foo*", "sshd.service", "sshd.service", "foo;id", "workers@1.service", "../bad", "bad\nname"}, serviceName)
	if !reflect.DeepEqual(names, []string{"nginx", "sshd.service", "workers@1.service"}) {
		t.Fatal(names)
	}
	p := parseUnits("Id=ssh.service\nNames=ssh.service sshd.service\nActiveState=active\nCPUUsageNSec=4500\n\nId=nginx.service\nActiveState=failed\n")
	if serviceState(p["sshd.service"]) != "running" || serviceState(p["nginx.service"]) != "stopped" || serviceState(p["missing"]) != "unknown" {
		t.Fatal(p)
	}
}

func TestClaimFailClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "receipt")
	good := Reboot{"job_1", "boot-a", 120}
	for _, job := range []Reboot{{"x", "boot-a", 100}, {"x", "boot-a", 161}, {"x", "boot-b", 120}, {"bad /", "boot-a", 120}} {
		if claim(path, &job, "boot-a", true, 100) == nil {
			t.Fatal("invalid job", job)
		}
	}
	if claim(path, &good, "boot-a", false, 100) == nil {
		t.Fatal("permission bypass")
	}
	if err := claim(path, &good, "boot-a", true, 100); err != nil {
		t.Fatal(err)
	}
	// Simulate process restart. The receipt is durable.
	if claim(path, &good, "boot-a", true, 100) == nil {
		t.Fatal("replayed job")
	}
	second := Reboot{"job-2", "boot-b", 420}
	if claim(path, &second, "boot-b", true, 399) == nil {
		t.Fatal("cooldown bypass")
	}
	if err := claim(path, &second, "boot-b", true, 400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if claim(path, &good, "boot-a", true, 100) == nil {
		t.Fatal("corrupt guard ignored")
	}
}

type mockRoundTrip func(*http.Request) (*http.Response, error)

func (fn mockRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }
func response(status int, text string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(text))}
}

func TestRebootAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name                string
		denied, executeFail bool
		calls               int
		acks                string
	}{
		{"normal", false, false, 1, "accepted"},
		{"denied", true, false, 0, "accepted failed"},
		{"executor failure", false, true, 1, "accepted failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Report{ID: "node", BootID: "boot1", AllowReboot: true, RX: 123}
			j := &Reboot{"j1", r.BootID, time.Now().Unix() + 45}
			path := filepath.Join(t.TempDir(), "receipt")
			var got []string
			e := newEndpoint("https://panel.example", "abc")
			e.client.Transport = mockRoundTrip(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path != PollPath || req.Method != "POST" || req.Header.Get("Authorization") != "Bearer abc" {
					t.Fatal("bad poll request")
				}
				var ack Report
				if err := json.NewDecoder(req.Body).Decode(&ack); err != nil || ack.ID != r.ID || ack.JobID != j.ID || ack.BootID != r.BootID || ack.RX != 0 {
					t.Fatal(ack, err)
				}
				got = append(got, ack.JobResult)
				if tc.denied {
					return response(403, "revoked"), nil
				}
				return response(200, "{}"), nil
			})
			calls := 0
			err := e.runJob(context.Background(), path, r, j, func(context.Context, *Reboot) error {
				calls++
				if _, err := os.Stat(path); err != nil || len(got) != 1 {
					t.Fatal("executed before durable claim and ACK")
				}
				if tc.executeFail {
					return errors.New("test")
				}
				return nil
			})
			if calls != tc.calls || strings.Join(got, " ") != tc.acks || (err == nil) != (tc.name == "normal") {
				t.Fatalf("%v %v %v", calls, got, err)
			}
		})
	}
}

func TestNoRedirectOrSecretInError(t *testing.T) {
	e := newEndpoint("https://panel.example", "secret")
	calls := 0
	e.client.Transport = mockRoundTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		r := response(307, "secret")
		r.Header.Set("Location", "https://elsewhere.example/")
		return r, nil
	})
	err := e.post(context.Background(), ReportPath, Report{}, &Directive{})
	if err == nil || calls != 1 || strings.Contains(err.Error(), "secret") {
		t.Fatal(calls, err)
	}
}
