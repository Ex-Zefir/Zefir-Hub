package hub

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	bolt "go.etcd.io/bbolt"
	"go/version"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

type release struct {
	Latest    string   `json:"latest"`
	Available bool     `json:"available"`
	Info      string   `json:"info"`
	Previous  []string `json:"previous"`
	Checked   int64    `json:"checked"`
	Status    string   `json:"status"`
}
type tracking struct {
	Current, Pending, Status string
	Previous                 []string
}

var tagOK = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
var repoOK = regexp.MustCompile(`^[a-zA-Z0-9_-]+/[a-zA-Z0-9_-][a-zA-Z0-9._-]*$`)

func atomicFile(path string, content []byte, mode os.FileMode) error {
	f, e := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	if _, e = f.Write(content); e == nil {
		e = f.Chmod(mode)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	return os.Rename(name, path)
}
func (c Config) tracker() (tracking, error) {
	var x tracking
	p, e := os.ReadFile(filepath.Join(c.Data, "versions.json"))
	if e != nil {
		return x, e
	}
	if json.Unmarshal(p, &x) != nil || !tagOK.MatchString(x.Current) || x.Pending != "" && !tagOK.MatchString(x.Pending) {
		return x, errors.New("неверный список версий")
	}
	return x, nil
}
func (c Config) saveTrack(x tracking) error {
	return atomicFile(filepath.Join(c.Data, "versions.json"), bytesOf(x), 0600)
}
func (c Config) previous() []string { x, _ := c.tracker(); return x.Previous }
func newer(candidate, current string) bool {
	if !tagOK.MatchString(candidate) || !tagOK.MatchString(current) {
		return false
	}
	a, b := "go"+candidate[1:], "go"+current[1:]
	return version.IsValid(a) && version.IsValid(b) && version.Compare(a, b) > 0
}

// Supervise commits the selection only after this child has served a health check.
func (h *Hub) syncActivation() {
	h.mu.Lock()
	defer h.mu.Unlock()
	x, err := h.tracker()
	if err != nil || x.Pending != "" || x.Current != h.Version {
		return
	}
	r := &h.d.Release
	r.Previous = x.Previous
	r.Available = newer(r.Latest, h.Version)
	if x.Status != "" && strings.HasPrefix(r.Status, "Переключение") {
		r.Status = x.Status
		h.audit(x.Status)
		h.persist()
	}
}
func (c Config) file(v string) string { return filepath.Join(c.Data, "versions", v) }
func get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, e := http.NewRequestWithContext(ctx, "GET", url, nil)
	if e != nil {
		return nil, e
	}
	cli := http.Client{Timeout: 70 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" || len(via) > 4 {
			return denied
		}
		return nil
	}}
	res, e := cli.Do(req)
	if e != nil {
		return nil, errors.New("не удалось связаться с GitHub")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub вернул HTTP %d", res.StatusCode)
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if e != nil || int64(len(b)) > limit {
		return nil, errors.New("ошибка чтения релиза")
	}
	return b, nil
}
func (c Config) stage(ctx context.Context, v string) error {
	key, e := base64.StdEncoding.DecodeString(c.PublicKey)
	if e != nil || len(key) != 32 {
		return errors.New("задайте открытый ключ подписи ZEFIR_PUBLIC_KEY")
	}
	name := "zefir-hub-linux-" + runtime.GOARCH
	root := "https://github.com/" + c.Repo + "/releases/download/" + v + "/" + name
	sig, e := get(ctx, root+".sig", 512)
	if e != nil {
		return e
	}
	data, e := get(ctx, root, 100<<20)
	if e != nil {
		return e
	}
	msg := fmt.Sprintf("%s\n%s\n%x", name, v, sha256.Sum256(data))
	if !ed25519.Verify(key, []byte(msg), sig) {
		return errors.New("подпись обновления недействительна")
	}
	return atomicFile(c.file(v), data, 0700)
}
func (h *Hub) versions(ctx context.Context, a, v string) (json.RawMessage, error) {
	if h.updating || h.switching {
		return nil, errors.New("операция с версиями уже выполняется")
	}
	if a != "rollback" && !repoOK.MatchString(h.Repo) {
		return nil, errors.New("укажите репозиторий ZEFIR_REPO в настройках установки")
	}
	h.updating = true
	defer func() { h.updating = false }()
	r := &h.d.Release
	if a == "versions" {
		h.mu.Unlock()
		b, e := get(ctx, "https://api.github.com/repos/"+h.Repo+"/releases/latest", 2<<20)
		h.mu.Lock()
		r.Checked = now()
		var d struct {
			Tag               string `json:"tag_name"`
			Body              string
			Draft, Prerelease bool
		}
		if e == nil && (json.Unmarshal(b, &d) != nil || d.Draft || d.Prerelease || !tagOK.MatchString(d.Tag)) {
			e = errors.New("нет стабильного релиза формата v1.2.3")
		}
		if e != nil {
			r.Status = e.Error()
			h.persist()
			return nil, e
		}
		r.Latest = d.Tag
		r.Available = newer(r.Latest, h.Version)
		r.Info = string([]rune(d.Body)[:min(1200, len([]rune(d.Body)))])
		r.Status = "Проверено"
		h.persist()
		return bytesOf(r), nil
	}
	for _, n := range h.d.Machines {
		if busyAgent(n) {
			return nil, errors.New("дождитесь завершения обновлений агентов")
		}
	}
	x, err := h.tracker()
	if err != nil || x.Current != h.Version || x.Pending != "" || os.Getenv("ZEFIR_READY") == "" {
		return nil, errors.New("для переключения требуется служба zefir-hub supervise")
	}
	if !tagOK.MatchString(v) || v == x.Current {
		return nil, bad
	}
	if a == "update" {
		if v != r.Latest || !newer(v, x.Current) {
			return nil, bad
		}
		h.mu.Unlock()
		err = h.stage(ctx, v)
		h.mu.Lock()
		if err != nil {
			return nil, err
		}
	} else if !slices.Contains(x.Previous, v) {
		return nil, missing
	}
	backup := filepath.Join(h.Data, "before-"+h.Version+".db")
	err = h.db.View(func(tx *bolt.Tx) error { return tx.CopyFile(backup+".tmp", 0600) })
	if err != nil || os.Rename(backup+".tmp", backup) != nil {
		return nil, errors.New("не удалось сохранить резервную копию")
	}
	x.Pending = v
	if err = h.saveTrack(x); err != nil {
		return nil, err
	}
	r.Status = "Переключение на " + v
	h.switching = true
	h.audit(r.Status)
	h.persist()
	time.AfterFunc(2*time.Second, func() { close(h.exit) })
	return bytesOf(M{"status": r.Status}), nil
}

// The parent is the original installation. It never replaces itself or the live database.
func Supervise(ctx context.Context, c Config) error {
	if e := os.MkdirAll(filepath.Join(c.Data, "versions"), 0700); e != nil {
		return e
	}
	x, e := c.tracker()
	if os.IsNotExist(e) {
		if !tagOK.MatchString(c.Version) {
			return bad
		}
		bin, e := os.Executable()
		if e != nil {
			return e
		}
		raw, e := os.ReadFile(bin)
		if e != nil {
			return e
		}
		if e = atomicFile(c.file(c.Version), raw, 0700); e != nil {
			return e
		}
		x = tracking{Current: c.Version}
		if e = c.saveTrack(x); e != nil {
			return e
		}
	} else if e != nil {
		return e
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		cand := x.Pending != ""
		version := x.Current
		if cand {
			version = x.Pending
		}
		nonce := token()
		cmd := exec.Command(c.file(version), "serve")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Env = append(os.Environ(), "ZEFIR_READY="+nonce, "ZEFIR_EXPECT="+version)
		done := make(chan error, 1)
		if e = cmd.Start(); e == nil {
			go func() { done <- cmd.Wait() }()
		} else {
			done <- e
		}
		started := false
		ticker := time.NewTicker(300 * time.Millisecond)
		deadline := time.NewTimer(25 * time.Second)
	wait:
		for {
			select {
			case <-ctx.Done():
				if cmd.Process != nil {
					_ = cmd.Process.Signal(os.Interrupt)
					select {
					case <-done:
					case <-time.After(8 * time.Second):
						_ = cmd.Process.Kill()
					}
				}
				ticker.Stop()
				deadline.Stop()
				return nil
			case e = <-done:
				break wait
			case <-deadline.C:
				if !started {
					_ = cmd.Process.Kill()
					<-done
					e = errors.New("превышено время запуска")
					break wait
				}
			case <-ticker.C:
				ready, _ := os.ReadFile(filepath.Join(c.Data, "ready"))
				if string(ready) != nonce {
					continue
				}
				if cand {
					old := x.Previous
					x.Previous = append([]string{x.Current}, slices.DeleteFunc(slices.Clone(old), func(s string) bool { return s == version })...)
					x.Previous = x.Previous[:min(3, len(x.Previous))]
					x.Current = version
					x.Pending = ""
					x.Status = "Запущена " + version
					if e = c.saveTrack(x); e != nil {
						_ = cmd.Process.Kill()
						return e
					}
					for _, v := range old {
						if tagOK.MatchString(v) && v != version && !slices.Contains(x.Previous, v) {
							os.Remove(c.file(v))
							os.Remove(filepath.Join(c.Data, "before-"+v+".db"))
						}
					}
				}
				started = true
				ticker.Stop()
				deadline.Stop()
			}
		}
		ticker.Stop()
		deadline.Stop()
		if ctx.Err() != nil {
			return nil
		}
		if !started && cand {
			x.Pending = ""
			x.Status = "Ошибка запуска " + version + ". Возврат на " + x.Current
			log.Print(x.Status)
			if e = c.saveTrack(x); e != nil {
				return e
			}
			// The previous executable checks the schema in open before accepting requests.
			continue
		}
		if e != nil {
			return e
		}
		if x, e = c.tracker(); e != nil {
			return e
		}
		if x.Pending == "" {
			return errors.New("дочерний процесс завершился")
		}
	}
}
