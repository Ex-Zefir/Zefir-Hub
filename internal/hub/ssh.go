package hub

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"golang.org/x/crypto/ssh"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type sshInput struct {
	Host, Username, Password, PrivateKey, Passphrase, Fingerprint, Name string
	Port                                                                int
	AllowReboot                                                         bool
}

func (h *Hub) installCommand(code string) string {
	return "curl -fsSL --proto '=https' '" + h.URL + "/agent.sh' -o /root/zefir-agent-install.sh && bash /root/zefir-agent-install.sh"
}
func (h *Hub) binary(arch string) string {
	if path, ok := h.agentPaths.Load(arch); ok {
		return path.(string)
	}
	return filepath.Join(h.Assets, "zefir-agent-linux-"+arch)
}
func normalizeSSH(r *sshInput) error {
	if r.Username == "" {
		r.Username = "root"
	}
	if r.Port == 0 {
		r.Port = 22
	}
	if r.Host == "" || len(r.Host) > 253 || r.Port < 1 || r.Port > 65535 || !regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`).MatchString(r.Username) {
		return bad
	}
	return nil
}
func (h *Hub) ssh(ctx context.Context, r sshInput, install bool) (json.RawMessage, error) {
	select {
	case h.sshLimit <- struct{}{}:
		defer func() { <-h.sshLimit }()
	default:
		return nil, errors.New("уже идут две установки")
	}
	if err := normalizeSSH(&r); err != nil {
		return nil, err
	}
	if !install {
		h.mu.Unlock()
		_, fp, e := connect(ctx, r, false)
		h.mu.Lock()
		if e != nil {
			return nil, e
		}
		return bytesOf(M{"fingerprint": fp}), nil
	}
	if r.Fingerprint == "" {
		return nil, errors.New("сверьте SHA256 ключа сервера")
	}
	n, code, e := h.create(r.Name)
	if e != nil {
		return nil, e
	}
	h.audit("Установка по SSH · " + n.Name)
	h.persist()
	h.mu.Unlock()
	e = h.deploy(ctx, r, code)
	h.mu.Lock()
	if n.Token == "" {
		if e == nil {
			e = errors.New("агент не зарегистрировался")
		}
		delete(h.d.Machines, n.ID)
	}
	if e != nil {
		h.audit("Ошибка установки · " + n.Name)
	} else {
		h.audit("Установлен агент · " + n.Name)
	}
	h.persist()
	return bytesOf(M{"id": n.ID}), e
}
func connect(ctx context.Context, r sshInput, auth bool) (*ssh.Client, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", r.Host)
	if err != nil || len(ips) == 0 {
		return nil, "", errors.New("адрес VPS не найден")
	}
	ip := ips[0].Unmap()
	if !ip.IsGlobalUnicast() || ip.Zone() != "" || ip.String() == "168.63.129.16" {
		return nil, "", errors.New("этот адрес не поддерживается")
	}
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(r.Port))
	return connectAddr(ctx, r, auth, addr)
}
func connectAddr(ctx context.Context, r sshInput, auth bool, addr string) (*ssh.Client, string, error) {
	var fp string
	cfg := &ssh.ClientConfig{User: r.Username, HostKeyCallback: func(_ string, _ net.Addr, pub ssh.PublicKey) error {
		fp = ssh.FingerprintSHA256(pub)
		if !auth || subtle.ConstantTimeCompare([]byte(fp), []byte(r.Fingerprint)) != 1 {
			return errors.New("проверка отпечатка")
		}
		return nil
	}}
	if auth {
		switch {
		case r.PrivateKey != "" && r.Password == "":
			var signer ssh.Signer
			var e error
			if r.Passphrase == "" {
				signer, e = ssh.ParsePrivateKey([]byte(r.PrivateKey))
			} else {
				signer, e = ssh.ParsePrivateKeyWithPassphrase([]byte(r.PrivateKey), []byte(r.Passphrase))
			}
			if e != nil {
				return nil, "", errors.New("проверьте приватный ключ и его пароль")
			}
			cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
		case r.Password != "" && r.PrivateKey == "" && r.Username == "root":
			cfg.Auth = []ssh.AuthMethod{ssh.Password(r.Password)}
		default:
			return nil, "", errors.New("нужен пароль root или приватный SSH-ключ")
		}
	}
	d := net.Dialer{}
	conn, e := d.DialContext(ctx, "tcp", addr)
	if e != nil {
		return nil, "", errors.New("не удалось подключиться к SSH")
	}
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	c, ch, req, e := ssh.NewClientConn(conn, addr, cfg)
	if e != nil {
		conn.Close()
		if fp != "" && !auth {
			return nil, fp, nil
		}
		if fp != "" && fp != r.Fingerprint {
			return nil, "", errors.New("отпечаток ключа VPS изменился. Установка остановлена")
		}
		return nil, "", errors.New("SSH отклонил подключение. Проверьте адрес и способ входа")
	}
	conn.SetDeadline(time.Now().Add(2 * time.Minute))
	return ssh.NewClient(c, ch, req), fp, nil
}

type limited struct{ b strings.Builder }

func (b *limited) Write(p []byte) (int, error) {
	if b.b.Len()+len(p) > 512 {
		return 0, io.ErrShortBuffer
	}
	return b.b.Write(p)
}
func (h *Hub) deploy(ctx context.Context, r sshInput, code string) error {
	c, _, e := connect(ctx, r, true)
	if e != nil {
		return e
	}
	return h.deployClient(ctx, r, code, c)
}

type sshRun func(command string, in io.Reader) (string, error)

func sshRunner(c *ssh.Client) sshRun {
	return func(command string, in io.Reader) (string, error) {
		s, e := c.NewSession()
		if e != nil {
			return "", e
		}
		defer s.Close()
		buf := &limited{}
		s.Stdin = in
		s.Stdout = buf
		e = s.Run(command)
		return strings.TrimSpace(buf.b.String()), e
	}
}
func (h *Hub) deployClient(ctx context.Context, r sshInput, code string, c *ssh.Client) error {
	defer c.Close()
	cancel := context.AfterFunc(ctx, func() { c.Close() })
	defer cancel()
	run := sshRunner(c)
	root := ""
	if r.Username != "root" {
		root = "sudo -n "
	}
	a, e := run("test -d /run/systemd/system && "+root+"true && uname -m", nil)
	if e != nil {
		return errors.New("требуется Linux с systemd и root или sudo без пароля")
	}
	arch := map[string]string{"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[a]
	if arch == "" {
		return errors.New("поддерживаются только amd64 и arm64")
	}
	f, e := os.Open(h.binary(arch))
	if e != nil {
		return errors.New("нет сборки агента для этой архитектуры")
	}
	defer f.Close()
	dir := "/tmp/zefir-" + token()[:18]
	if _, e = run("umask 077; mkdir "+dir, nil); e != nil {
		return errors.New("не создан временный каталог на VPS")
	}
	defer run("rm -f "+dir+"/agent && rmdir "+dir, nil)
	if _, e = run("umask 077; cat > "+dir+"/agent && chmod 700 "+dir+"/agent", f); e != nil {
		return errors.New("ошибка передачи файла по SSH")
	}
	cmd := root + dir + "/agent --install --code-stdin --panel '" + h.URL + "'"
	if r.AllowReboot {
		cmd += " --allow-reboot"
	}
	if _, e = run(cmd, strings.NewReader(code+"\n")); e != nil {
		return errors.New("установка не завершена. Проверьте доступ к панели по HTTPS, наличие прав, прежнюю установку и systemd")
	}
	return nil
}
