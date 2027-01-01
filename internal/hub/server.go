package hub

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"zefir/internal/agent"
	"zefir/internal/bot"
	"zefir/internal/checks"
)

//go:embed web/*.css web/*.js web/*.html web/*.svg web/*.jpg web/*.webp
var files embed.FS
var siteURL = regexp.MustCompile(`^https://[a-zA-Z0-9.-]+(:[0-9]{1,5})?$`)

func (h *Hub) start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(4 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case t := <-ticker.C:
				h.tick(t.Unix())
			}
		}
	}()
	if h.Demo {
		return
	}
	go h.prepareAgentInstallers(ctx)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-h.edits:
				if h.tg.Edit(ctx, m.chat, m.id, m.text) != nil {
					_, _ = h.tg.Send(ctx, m.chat, m.text)
				}
			}
		}
	}()
	go h.tg.Run(ctx)
	go func() {
		for {
			_ = h.gp.Refresh(ctx)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Minute):
			}
		}
	}()
}
func Serve(ctx context.Context, c Config) error {
	host, _, e := net.SplitHostPort(c.Listen)
	if e != nil || !net.ParseIP(host).IsLoopback() {
		return errors.New("используйте 127.0.0.1:порт для Nginx")
	}
	if !c.Demo && (!siteURL.MatchString(c.URL) || c.Owner <= 0 || c.Telegram == "") {
		return errors.New("нужны ZEFIR_URL (https://домен), ZEFIR_OWNER и ZEFIR_BOT_TOKEN")
	}
	ln, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h, e := open(ctx, c)
	if e != nil {
		return e
	}
	if c.Demo {
		h.seed()
	} else {
		h.xray = checks.NewXrayPool(ctx, h.xraySnapshot, h.poolSources)
		defer func() { cancel(); h.xray.Wait() }()
	}
	srv := http.Server{Handler: h.routes(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 160 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	log.Printf("Zefir Hub %s · %s", c.Version, c.URL)
	if ready := os.Getenv("ZEFIR_READY"); ready != "" {
		probe := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		res, err := probe.Get("http://" + ln.Addr().String() + "/healthz")
		if err != nil {
			return err
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return errors.New("проверка запуска панели не пройдена")
		}
		if err := atomicFile(filepath.Join(c.Data, "ready"), []byte(ready), 0600); err != nil {
			return err
		}
		for i := 0; i < 80; i++ {
			if x, err := c.tracker(); err == nil && x.Pending == "" && x.Current == c.Version {
				break
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(100 * time.Millisecond):
			}
		}
		h.syncActivation()
	}
	h.start(ctx)
	select {
	case e := <-done:
		return e
	case <-ctx.Done():
	case <-h.exit:
	}
	cancel()
	stop, end := context.WithTimeout(context.Background(), 8*time.Second)
	defer end()
	return srv.Shutdown(stop)
}
func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func reply(w http.ResponseWriter, v any, e error) {
	if e != nil {
		status := 400
		if errors.Is(e, denied) {
			status = 403
		}
		write(w, status, M{"error": e.Error()})
		return
	}
	write(w, 200, v)
}
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") || json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(v) != nil {
		reply(w, nil, bad)
		return false
	}
	return true
}
func (h *Hub) session(r *http.Request) int64 {
	c, e := r.Cookie("hub_session")
	if e != nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.sessions[hash(c.Value)]
	if a.Expires > now() && h.role(a.User) {
		return a.User
	}
	return 0
}
func (h *Hub) auth(w http.ResponseWriter, r *http.Request) {
	var a struct {
		Code, InitData string
		Demo           bool
	}
	if !decode(w, r, &a) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	u := int64(0)
	switch {
	case h.Demo && a.Demo:
		u = h.Owner
	case a.Code != "":
		k := hash(a.Code)
		link := h.links[k]
		delete(h.links, k)
		if link.Expires > now() {
			u = link.User
		}
	case a.InitData != "":
		u, _ = bot.VerifyInitData(h.Telegram, a.InitData, time.Now())
	}
	if !h.role(u) {
		reply(w, nil, errors.New("ссылка истекла или доступ закрыт. Запросите /login у бота"))
		return
	}
	t := token()
	h.sessions[hash(t)] = session{u, now() + 12*3600}
	cookie := &http.Cookie{Name: "hub_session", Value: t, Path: "/", HttpOnly: true, Secure: !h.Demo, SameSite: http.SameSiteLaxMode, MaxAge: 43200}
	if a.InitData != "" && a.Code == "" && !h.Demo {
		cookie.Partitioned = true
		cookie.SameSite = http.SameSiteNoneMode
	}
	http.SetCookie(w, cookie)
	write(w, 200, M{"ok": true})
}
func (h *Hub) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { write(w, 200, M{"status": "ok", "version": h.Version}) })
	mux.HandleFunc("GET /api/public", func(w http.ResponseWriter, r *http.Request) { write(w, 200, h.public()) })
	mux.HandleFunc("POST /api/auth", h.auth)
	mux.HandleFunc("POST /api/action/{action}", func(w http.ResponseWriter, r *http.Request) {
		u := h.session(r)
		if u == 0 {
			write(w, 401, M{"error": "Войдите через Telegram"})
			return
		}
		var data json.RawMessage
		if !decode(w, r, &data) {
			return
		}
		a := r.PathValue("action")
		if a == "logout" {
			c, _ := r.Cookie("hub_session")
			h.mu.Lock()
			delete(h.sessions, hash(c.Value))
			h.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "hub_session", Path: "/", MaxAge: -1, Secure: !h.Demo, HttpOnly: true, SameSite: http.SameSiteLaxMode})
			if !h.Demo {
				http.SetCookie(w, &http.Cookie{Name: "hub_session", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, Partitioned: true, SameSite: http.SameSiteNoneMode})
			}
			write(w, 200, M{})
			return
		}
		v, e := h.dispatch(r.Context(), u, 0, 0, a, data)
		reply(w, v, e)
	})
	mux.HandleFunc("POST "+agent.EnrollPath, func(w http.ResponseWriter, r *http.Request) {
		var req agent.EnrollRequest
		if !decode(w, r, &req) {
			return
		}
		a, e := h.enroll(req)
		reply(w, a, e)
	})
	for _, p := range []string{agent.ReportPath, agent.PollPath} {
		mux.HandleFunc("POST "+p, func(w http.ResponseWriter, r *http.Request) {
			var report agent.Report
			if !decode(w, r, &report) {
				return
			}
			key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok {
				reply(w, nil, denied)
				return
			}
			d, e := h.report(report, key, p == agent.PollPath)
			reply(w, d, e)
		})
	}
	mux.HandleFunc("GET /agent.sh", h.script)
	mux.HandleFunc("GET /api/agent/update/{id}", h.downloadAgent)
	mux.HandleFunc("GET /downloads/{arch}", func(w http.ResponseWriter, r *http.Request) {
		arch := r.PathValue("arch")
		if arch != "amd64" && arch != "arm64" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeFile(w, r, h.binary(arch))
	})
	web, _ := fs.Sub(files, "web")
	static := http.FileServer(http.FS(web))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/logo.webp", "/mascot.jpg", "/wave.svg", "/tg-overview.jpg", "/tg-reboot.jpg":
			w.Header().Set("Cache-Control", "public, max-age=86400")
		}
		static.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'self' https://web.telegram.org https://*.telegram.org; object-src 'none'; form-action 'self'")
		if h.Demo && r.Host != strings.TrimPrefix(h.URL, "http://") {
			http.Error(w, "loopback only", 403)
			return
		}
		if r.Method == "POST" && !strings.HasPrefix(r.URL.Path, "/api/agent/") {
			if r.Header.Get("Origin") != h.URL || r.Header.Get("X-Zefir") != "1" {
				reply(w, nil, denied)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}
func (h *Hub) script(w http.ResponseWriter, r *http.Request) {
	sums := map[string]string{}
	for _, a := range []string{"amd64", "arm64"} {
		f, e := os.Open(h.binary(a))
		if e != nil {
			http.Error(w, "agent binaries unavailable", 503)
			return
		}
		hash := sha256.New()
		_, e = io.Copy(hash, f)
		f.Close()
		if e != nil {
			http.Error(w, "read error", 500)
			return
		}
		sums[a] = fmt.Sprintf("%x", hash.Sum(nil))
	}
	w.Header().Set("Content-Type", "text/plain")
	fmt.Fprintf(w, `#!/bin/bash
set -euo pipefail
umask 077
[[ $EUID = 0 ]] || { echo "Запустите от root"; exit 1; }
case "$(uname -m)" in
 x86_64) arch=amd64; digest=%s ;;
 aarch64|arm64) arch=arm64; digest=%s ;;
 *) echo "Архитектура не поддерживается"; exit 1 ;;
esac
f=$(mktemp)
trap 'rm -f -- "$f"' EXIT
curl -fsS --proto '=https' '%s/downloads/'"$arch" -o "$f"
echo "$digest  $f" | sha256sum -c -
chmod 700 "$f"
code=""
if [[ -z "$code" ]]; then read -rsp 'Код регистрации: ' code </dev/tty; fi
extra=()
if [[ ${1:-} == --allow-reboot ]]; then extra+=(--allow-reboot); fi
"$f" --panel '%s' --install --code-stdin "${extra[@]}" <<<"$code"
`, sums["amd64"], sums["arm64"], h.URL, h.URL)
}
