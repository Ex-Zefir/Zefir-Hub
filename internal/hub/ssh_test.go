package hub

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// This SSH peer is bound to the loopback interface only. It recognizes exec
// frames but never passes a command to a shell or starts any subprocess.
type recordedSSH struct {
	command string
	input   []byte
}
type localSSH struct {
	addr, fp, key, lockedKey, arch string
	refuseInstall                  bool
	passwordAuth, publicAuth       atomic.Int32
	mu                             sync.Mutex
	calls                          []recordedSSH
}

const sshTestPassword = "test-only-secret"
const sshTestPassphrase = "temporary-passphrase"

func newLocalSSH(t *testing.T, arch string, fail bool) *localSSH {
	t.Helper()
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	person, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := ssh.MarshalPrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	locked, err := ssh.MarshalPrivateKeyWithPassphrase(priv, "test", []byte(sshTestPassphrase))
	if err != nil {
		t.Fatal(err)
	}
	f := &localSSH{arch: arch, refuseInstall: fail, fp: ssh.FingerprintSHA256(host.PublicKey()), key: string(pem.EncodeToMemory(plain)), lockedKey: string(pem.EncodeToMemory(locked))}
	denied := errors.New("test-only rejection")
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(m ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			f.passwordAuth.Add(1)
			if m.User() == "root" && string(p) == sshTestPassword {
				return nil, nil
			}
			return nil, denied
		},
		PublicKeyCallback: func(m ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			f.publicAuth.Add(1)
			if m.User() == "operator" && bytes.Equal(person.PublicKey().Marshal(), k.Marshal()) {
				return nil, nil
			}
			return nil, denied
		},
	}
	cfg.AddHostKey(host)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.addr = l.Addr().String()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			conn.SetDeadline(time.Now().Add(12 * time.Second))
			server, chans, requests, err := ssh.NewServerConn(conn, cfg)
			if err != nil {
				conn.Close()
				continue
			}
			go ssh.DiscardRequests(requests)
			for ch := range chans {
				if ch.ChannelType() != "session" {
					ch.Reject(ssh.UnknownChannelType, "session only")
					continue
				}
				f.record(ch)
			}
			server.Close()
		}
	}()
	t.Cleanup(func() {
		l.Close()
		select {
		case <-done:
		case <-time.After(14 * time.Second):
			t.Error("SSH peer did not exit")
		}
	})
	return f
}

func (f *localSSH) record(ch ssh.NewChannel) {
	c, rq, err := ch.Accept()
	if err != nil {
		return
	}
	defer c.Close()
	for r := range rq {
		var e struct{ Command string }
		if r.Type != "exec" || ssh.Unmarshal(r.Payload, &e) != nil {
			r.Reply(false, nil)
			continue
		}
		r.Reply(true, nil)
		data, _ := io.ReadAll(io.LimitReader(c, 1<<20))
		f.mu.Lock()
		f.calls = append(f.calls, recordedSSH{e.Command, data})
		f.mu.Unlock()
		status := uint32(0)
		switch {
		case strings.Contains(e.Command, "uname -m"):
			io.WriteString(c, f.arch+"\n")
		case strings.Contains(e.Command, "--install") && f.refuseInstall:
			io.WriteString(c, "test-only-secret from untrusted remote")
			status = 1
		}
		c.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return
	}
}

func TestSSHFingerprintAndAuthentication(t *testing.T) {
	f := newLocalSSH(t, "x86_64", false)
	ctx := context.Background()
	in := sshInput{Username: "root", Password: sshTestPassword}
	client, fp, err := connectAddr(ctx, in, false, f.addr)
	if err != nil || client != nil || fp != f.fp || f.passwordAuth.Load() != 0 || f.publicAuth.Load() != 0 {
		t.Fatal("host discovery sent credentials or failed", err)
	}
	in.Fingerprint = "SHA256:other"
	if _, _, err := connectAddr(ctx, in, true, f.addr); err == nil || f.passwordAuth.Load() != 0 {
		t.Fatal("mismatched host was trusted or password disclosed")
	}
	in.Fingerprint = f.fp
	in.Password = "rejected-password"
	if _, _, err := connectAddr(ctx, in, true, f.addr); err == nil || strings.Contains(err.Error(), in.Password) || f.passwordAuth.Load() != 1 {
		t.Fatal("wrong password accepted or leaked")
	}
	for _, bad := range []sshInput{
		{Username: "operator", Fingerprint: f.fp, Password: sshTestPassword},
		{Username: "root", Fingerprint: f.fp, PrivateKey: f.key, Password: sshTestPassword},
		{Username: "operator", Fingerprint: f.fp, PrivateKey: f.lockedKey, Passphrase: "invalid"},
		{Username: "operator", Fingerprint: f.fp, PrivateKey: "malformed"},
	} {
		c, _, err := connectAddr(ctx, bad, true, f.addr)
		if c != nil {
			c.Close()
		}
		if err == nil || f.publicAuth.Load() != 0 || f.passwordAuth.Load() != 1 {
			t.Fatal("invalid combination reached peer")
		}
	}
	for _, host := range []string{"127.0.0.1", "::1"} {
		if _, _, err := connect(ctx, sshInput{Host: host, Port: 22}, false); err == nil {
			t.Fatal("unsafe address accepted")
		}
	}
}

func TestSSHInstallProtocol(t *testing.T) {
	for _, tc := range []struct {
		name, arch, asset, user   string
		encrypted, reboot, refuse bool
	}{
		{"password", "x86_64", "amd64", "root", false, false, false},
		{"key", "aarch64", "arm64", "operator", false, true, false},
		{"encrypted", "arm64", "arm64", "operator", true, false, false},
		{"failed_install", "x86_64", "amd64", "root", false, true, true},
		{"unknown_arch", "mips", "", "root", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Hub{Config: Config{URL: "https://control.example.org", Assets: t.TempDir()}}
			for _, arch := range []string{"amd64", "arm64"} {
				if err := os.WriteFile(h.binary(arch), []byte("agent\x00"+arch), 0600); err != nil {
					t.Fatal(err)
				}
			}
			f := newLocalSSH(t, tc.arch, tc.refuse)
			r := sshInput{Username: tc.user, Fingerprint: f.fp, AllowReboot: tc.reboot}
			sudo := ""
			if tc.user == "root" {
				r.Password = sshTestPassword
			} else {
				sudo = "sudo -n "
				r.PrivateKey = f.key
				if tc.encrypted {
					r.PrivateKey = f.lockedKey
					r.Passphrase = sshTestPassphrase
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			c, fp, err := connectAddr(ctx, r, true, f.addr)
			if err != nil || fp != f.fp {
				t.Fatal("test authentication", err)
			}
			const code = "one-time-code-ABC"
			err = h.deployClient(ctx, r, code, c)
			if (err != nil) != (tc.refuse || tc.asset == "") {
				t.Fatal("unexpected install result", err)
			}
			if err != nil && (strings.Contains(err.Error(), sshTestPassword) || strings.Contains(err.Error(), code)) {
				t.Fatal("leaked credential in error")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.calls) < 1 || !strings.Contains(f.calls[0].command, "uname -m") {
				t.Fatal("no system check")
			}
			if tc.asset == "" {
				if len(f.calls) != 1 {
					t.Fatal("attempted install for unsupported architecture")
				}
				return
			}
			if len(f.calls) != 5 {
				t.Fatalf("expected architecture, mkdir, write, install, cleanup, got %d calls", len(f.calls))
			}
			for i, call := range f.calls {
				for _, s := range []string{code, sshTestPassword, sshTestPassphrase, "PRIVATE KEY"} {
					if strings.Contains(call.command, s) || i != 3 && bytes.Contains(call.input, []byte(s)) {
						t.Fatal("credential included in command or sent early")
					}
				}
			}
			if string(f.calls[2].input) != "agent\x00"+tc.asset {
				t.Fatal("wrong agent binary or transfer corrupted")
			}
			op := f.calls[3]
			if string(op.input) != code+"\n" || !strings.Contains(op.command, "--code-stdin") || !strings.Contains(op.command, "--panel '"+h.URL+"'") || strings.Contains(op.command, "--allow-reboot") != tc.reboot {
				t.Fatal("unexpected installation flags")
			}
			if !strings.HasPrefix(op.command, sudo+"/tmp/zefir-") || !strings.Contains(f.calls[4].command, "rmdir") {
				t.Fatal("wrong privilege or missing cleanup")
			}
		})
	}
}
