package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const fixtureNode = "ssh-ABC_1234"

func TestSSHUpgradeProtocol(t *testing.T) {
	for _, tc := range []struct {
		name, cpu, arch, user, decision string
	}{
		{"root", "x86_64", "amd64", "root", "accept"},
		{"key", "aarch64", "arm64", "operator", "accept"},
		{"timeout", "arm64", "arm64", "operator", "reject"},
		{"wrong_arch", "x86_64", "arm64", "root", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := newLocalSSH(t, tc.cpu, false)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			r := sshInput{Username: tc.user, Fingerprint: peer.fp}
			prefix := ""
			if tc.user == "operator" {
				r.PrivateKey = peer.key
				prefix = "sudo -n "
			} else {
				r.Password = sshTestPassword
			}
			c, _, err := connectAddr(ctx, r, true, peer.addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			image := []byte("signed\x00fixture")
			polled := false
			err = upgradeSessions(ctx, sshRunner(c), tc.user, fixtureNode, tc.arch, "v0.2.0", image, func() bool {
				polled = true
				return tc.decision == "accept"
			}, time.Millisecond)
			if (err == nil) != (tc.decision == "accept") {
				t.Fatalf("unexpected result: %v", err)
			}
			peer.mu.Lock()
			defer peer.mu.Unlock()
			if tc.decision == "" {
				if len(peer.calls) != 1 || polled {
					t.Fatal("transfer attempted for another architecture")
				}
				return
			}
			if len(peer.calls) != 3 || !polled {
				t.Fatal("missing upgrade stage")
			}
			stage, decision := peer.calls[1], peer.calls[2]
			for i, call := range peer.calls {
				if strings.Contains(call.command, sshTestPassword) || strings.Contains(call.command, "PRIVATE KEY") || strings.Contains(call.command, "--install") || strings.Contains(call.command, "--allow-reboot") || strings.Contains(call.command, "--code-stdin") {
					t.Fatal("secret or reinstall flag in upgrade")
				}
				if i != 1 && len(call.input) > 0 {
					t.Fatal("unexpected SSH input")
				}
			}
			if !bytes.Equal(stage.input, image) || !strings.HasPrefix(stage.command, prefix+"/bin/bash -c ") || !strings.HasPrefix(decision.command, prefix+"/bin/bash -c ") {
				t.Fatal("unexpected privilege or image")
			}
			for _, needle := range []string{"--check-id", fixtureNode, fmt.Sprintf("%x", sha256.Sum256(image)), "systemd-run", "flock -n", "mv -Tf", "trap restore EXIT"} {
				if !strings.Contains(stage.command, needle) {
					t.Fatalf("missing step %s", needle)
				}
			}
			if !strings.Contains(decision.command, "'"+tc.decision+"'") {
				t.Fatal("wrong confirmation")
			}
		})
	}
}

func TestSSHUpgradeFailures(t *testing.T) {
	r := sshInput{Host: "127.0.0.1"}
	ctx := context.Background()
	if err := upgradeViaSSH(ctx, r, fixtureNode, "amd64", "v0.2.0", []byte("fixture"), func() bool { return true }); err == nil || !strings.Contains(err.Error(), "SHA256") {
		t.Fatal("fingerprint required")
	}
	r.Fingerprint = "fake"
	for _, tc := range [][3]string{{"unsafe' node", "amd64", "v0.2.0"}, {fixtureNode, "amd64", "v0.1.0"}, {fixtureNode, "amd64", "v0.2.0;cmd"}, {fixtureNode, "invalid", "v0.2.0"}} {
		if !errors.Is(upgradeViaSSH(ctx, r, tc[0], tc[1], tc[2], []byte("fixture"), func() bool { return true }), bad) {
			t.Fatal("invalid update reached SSH")
		}
	}
	for _, failAt := range []int{1, 2, 3} {
		n := 0
		run := func(cmd string, in io.Reader) (string, error) {
			n++
			if n == failAt {
				return sshTestPassword, errors.New(sshTestPassword)
			}
			return "x86_64", nil
		}
		err := upgradeSessions(ctx, run, "root", fixtureNode, "amd64", "v0.2.0", []byte("fixture"), func() bool { return true }, time.Second)
		if err == nil || strings.Contains(err.Error(), sshTestPassword) || n != failAt {
			t.Fatal("unsafe SSH failure", failAt)
		}
	}
}

// Only run the embedded scripts in a fresh temporary tree. Stub every
// privileged tool and replace absolute host paths before starting Bash.
func TestSSHUpgradeWorker(t *testing.T) {
	shell, err := exec.LookPath("bash")
	if err != nil && runtime.GOOS == "windows" {
		shell = filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe")
		_, err = os.Stat(shell)
	}
	if err != nil {
		t.Skip("Bash unavailable")
	}
	if runtime.GOOS == "windows" && exec.Command(shell, "-c", "true").Run() != nil {
		t.Skip("Git Bash cannot start on this Windows host")
	}
	const fakeTools = `
fake_transient() {
    shift 3
    "$@" </dev/null >worker.log 2>&1 &
}
flock() { :; }
stat() {
    if [[ "$2" == %u ]]; then echo 0; else echo 755; fi
}
uname() { echo x86_64; }
timeout() { shift; "$@"; }
fake_service() {
    [[ "${!#}" == zefir-agent.service ]] || exit 3
    if [[ "$1" == restart ]]; then
        echo restart >>restarts
        if [[ -f fail-once ]]; then rm fail-once; return 1; fi
    fi
}
`
	const oldImage = "#!/bin/bash\necho v0.1.0\n"
	const newImage = `#!/bin/bash
if [[ "$1" == --version ]]; then echo v0.2.0; exit 0; fi
[[ "$1" == --check-id && "$2" == ssh-ABC_1234 ]]
`
	const cfg = "etc/zefir-agent/config.json"
	const bin = "usr/local/bin/zefir-agent"
	for _, mode := range []string{"commit", "no-report", "disconnect", "restart-failure", "wrong-id", "wrong-digest"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			for _, path := range []string{bin, cfg} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, path)), 0700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path, s string, mode os.FileMode) {
				if err := os.WriteFile(filepath.Join(dir, path), []byte(s), mode); err != nil {
					t.Fatal(err)
				}
			}
			write(bin, oldImage, 0755)
			write(cfg, "unchanged secret", 0640)
			if mode == "restart-failure" {
				write("fail-once", "", 0600)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256([]byte(newImage)))
			id := fixtureNode
			if mode == "wrong-id" {
				id = "wrong-id"
			}
			if mode == "wrong-digest" {
				digest = "wrong"
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			run := func(script string, input string, args ...string) error {
				script = strings.NewReplacer(
					"/usr/local", "usr/local", "/etc/zefir-agent", "etc/zefir-agent",
					"systemctl", "fake_service", "systemd-run", "fake_transient", "chown 0:0", ":",
					"umask 077", "umask 077\n"+fakeTools,
					"i<45", "i<20", "sleep 1", "sleep 0.1",
				).Replace(upgradePrelude + script)
				if strings.Contains(script, "systemctl") || strings.Contains(script, "systemd-run") || strings.Contains(script, "/usr/local") || strings.Contains(script, "/etc/zefir-agent") {
					t.Fatal("unstubbed remote command")
				}
				cmd := exec.CommandContext(ctx, shell, append([]string{"-c", script, "--", "fixture"}, args...)...)
				cmd.Dir = dir
				cmd.Stdin = strings.NewReader(input)
				b, err := cmd.CombinedOutput()
				if err != nil && len(b) > 0 {
					t.Log(string(b))
				}
				return err
			}
			err := run(upgradeStage, newImage, id, "amd64", "v0.2.0", digest)
			fail := mode == "wrong-id" || mode == "wrong-digest" || mode == "restart-failure"
			if (err != nil) != fail {
				log, _ := os.ReadFile(filepath.Join(dir, "worker.log"))
				t.Fatalf("unexpected staging result %v: %s", err, log)
			}
			if mode == "commit" || mode == "no-report" {
				decision := "reject"
				if mode == "commit" {
					decision = "accept"
				}
				if err := run(upgradeDecision, "", decision, digest); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "disconnect" {
				for {
					if _, err := os.Stat(filepath.Join(dir, "usr/local/bin/.zefir-upgrade-fixture")); os.IsNotExist(err) {
						break
					}
					if ctx.Err() != nil {
						t.Fatal("local rollback did not finish")
					}
					time.Sleep(50 * time.Millisecond)
				}
			}
			want, restarts := oldImage, 2
			if mode == "commit" {
				want, restarts = newImage, 1
			}
			if mode == "wrong-id" || mode == "wrong-digest" {
				restarts = 0
			}
			got, _ := os.ReadFile(filepath.Join(dir, bin))
			config, _ := os.ReadFile(filepath.Join(dir, cfg))
			calls, _ := os.ReadFile(filepath.Join(dir, "restarts"))
			if string(got) != want || string(config) != "unchanged secret" || strings.Count(string(calls), "restart") != restarts {
				t.Fatalf("unexpected image, configuration or restart count (%d)", strings.Count(string(calls), "restart"))
			}
		})
	}
}
