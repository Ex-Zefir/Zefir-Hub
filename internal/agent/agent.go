package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const configPath = "/etc/zefir-agent/config.json"

type config struct {
	EnrollResponse
	Panel       string `json:"panel"`
	AllowReboot bool   `json:"allowReboot"`
}

func loadConfig(path string) (config, error) {
	var cfg config
	raw, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if json.Unmarshal(raw, &cfg) != nil || !safeString(cfg.Token) || !safeString(cfg.ID) {
		return cfg, errors.New("неверный файл конфигурации агента")
	}
	cfg.Panel, err = panelURL(cfg.Panel)
	return cfg, err
}

func checkID(path, id string) error {
	c, err := loadConfig(path)
	if err != nil || c.ID != id {
		return errors.New("конфигурация агента не соответствует VPS")
	}
	return nil
}

func Run(args []string) error {
	if len(args) > 0 && args[0] == "--control-allow" {
		return configureControl(args[1:])
	}
	if len(args) == 1 && args[0] == "--local-control" {
		return helper(args[0])
	}
	if len(args) > 0 && args[0] == "--menu-state" {
		return menuState(args[1:])
	}
	if len(args) == 1 && args[0] == "--restore-units" {
		return restoreUnits()
	}
	if len(args) == 2 && args[0] == "--check-id" {
		return checkID(configPath, args[1])
	}
	f := flag.NewFlagSet("zefir-agent", flag.ContinueOnError)
	install := f.Bool("install", false, "зарегистрировать VPS и установить службу systemd")
	panel := f.String("panel", "", "HTTPS-адрес панели")
	stdin := f.Bool("code-stdin", false, "прочитать одноразовый код из первой строки stdin")
	code := f.String("code", "", "одноразовый код, вместо передачи через аргументы рекомендуется --code-stdin")
	reboot := f.Bool("allow-reboot", false, "разрешить штатную перезагрузку VPS при установке")
	path := f.String("config", configPath, "конфигурация службы")
	version := f.Bool("version", false, "показать версию")
	if len(args) == 1 && (args[0] == "--local-reboot" || args[0] == "--local-observer") {
		return helper(args[0])
	}
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New("неизвестные параметры запуска")
	}
	if *version {
		fmt.Println(Version)
		return nil
	}
	if *install {
		p, err := panelURL(*panel)
		if err != nil {
			return err
		}
		if *stdin {
			if *code != "" {
				return errors.New("задайте только один источник кода")
			}
			*code, err = readCode(os.Stdin)
			if err != nil {
				return err
			}
		}
		if *path != configPath || !safeString(*code) {
			return errors.New("для установки нужны --panel https://host и --code-stdin")
		}
		return setup(p, *code, *reboot)
	}
	if *code != "" || *panel != "" || *stdin || *reboot {
		return errors.New("для новой регистрации укажите --install")
	}
	return serve(*path)
}

func readCode(src io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(src, 1025)).ReadString('\n')
	if (err != nil && !errors.Is(err, io.EOF)) || len(line) > 1024 {
		return "", errors.New("не удалось прочитать код регистрации")
	}
	line = strings.TrimSpace(line)
	if !safeString(line) {
		return "", errors.New("неверный код регистрации")
	}
	return line, nil
}

func safeString(s string) bool {
	if s == "" || len(s) > 1024 {
		return false
	}
	for _, c := range s {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

func panelURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || strings.Contains(u.Path, "..") || strings.Contains(u.Path, "\\") {
		return "", errors.New("нужен адрес панели https://host без логина, пароля, параметров и фрагмента")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func interval(sec int) time.Duration {
	if sec <= 0 {
		return 30 * time.Second
	}
	return time.Duration(min(86400, max(5, sec))) * time.Second
}

type linkStats struct{ rtt, loss *float64 }
type endpoint struct {
	panel, token string
	client       *http.Client
	link         linkStats
}

func newEndpoint(panel, token string) *endpoint {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	tr.MaxResponseHeaderBytes = 65536
	return &endpoint{panel: panel, token: token, client: &http.Client{Timeout: 10 * time.Second, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// post uses fixed paths. Neither response bodies nor URLs appear in errors.
func (e *endpoint) post(ctx context.Context, path string, body, resp any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return errors.New("ошибка сериализации сообщения")
	}
	var conn net.Conn
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { conn = info.Conn }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, e.panel+path, bytes.NewReader(raw))
	if err != nil {
		return errors.New("неверный адрес панели")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "zefir-agent/"+Version)
	if e.token != "" {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}
	res, err := e.client.Do(req)
	if err != nil {
		return errors.New("ошибка HTTPS при связи с панелью")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("ответ панели HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	if err != nil || len(data) > 65536 || json.Unmarshal(data, resp) != nil {
		return errors.New("неверный ответ панели")
	}
	e.link = linkInfo(conn)
	return nil
}

func atomicWrite(path string, b []byte, mode os.FileMode, gid int) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".zefir-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if gid >= 0 {
		if err = file.Chown(0, gid); err != nil {
			return err
		}
	}
	if err = file.Chmod(mode); err != nil {
		return err
	}
	if _, err = file.Write(b); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), path); err != nil {
		return err
	}
	if dirHandle, e := os.Open(dir); e == nil {
		defer dirHandle.Close()
		return syncDir(dirHandle)
	} else {
		return e
	}
}

var validJob = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)

type receipt struct {
	ID   string
	Time int64
}

func live(job *Reboot, bootID string, now int64) bool {
	return job != nil && bootID != "" && job.BootID == bootID && validJob.MatchString(job.ID) && now < job.Expires && job.Expires <= now+60
}

// claim must complete before calling the local broker. A failed operation
// cannot be retried implicitly on a network timeout or daemon restart.
func claim(path string, job *Reboot, bootID string, enabled bool, now int64) error {
	if !enabled || !live(job, bootID, now) {
		return errors.New("команда недействительна или перезагрузка запрещена")
	}
	data, err := os.ReadFile(path)
	if err == nil {
		var old receipt
		if json.Unmarshal(data, &old) != nil || old.ID == job.ID || old.Time <= 0 || now < old.Time+300 {
			return errors.New("блокировка повторной команды")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	b, _ := json.Marshal(receipt{ID: job.ID, Time: now})
	return atomicWrite(path, b, 0600, -1)
}

// acknowledge sends no counters. Poll responses must never be treated as
// fresh metric samples when the reporting interval is longer than 10s.
func (e *endpoint) acknowledge(ctx context.Context, r Report, job *Reboot, result string) error {
	data := Report{ID: r.ID, BootID: r.BootID, JobID: job.ID, JobResult: result}
	return e.post(ctx, PollPath, data, &Directive{})
}

func (e *endpoint) runJob(ctx context.Context, path string, r Report, job *Reboot, executor func(context.Context, *Reboot) error) error {
	if job == nil {
		return nil
	}
	if err := claim(path, job, r.BootID, r.AllowReboot, time.Now().Unix()); err != nil {
		if validJob.MatchString(job.ID) {
			_ = e.acknowledge(ctx, r, job, "failed")
		}
		return err
	}
	if err := e.acknowledge(ctx, r, job, "accepted"); err != nil {
		_ = e.acknowledge(ctx, r, job, "failed")
		return err
	}
	if ctx.Err() != nil || !live(job, r.BootID, time.Now().Unix()) || executor(ctx, job) != nil {
		_ = e.acknowledge(ctx, r, job, "failed")
		return errors.New("перезагрузка не подтверждена, команда не будет повторена")
	}
	return nil
}
