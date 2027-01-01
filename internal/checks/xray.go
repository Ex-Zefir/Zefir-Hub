package checks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Paths and credentials never appear in the source list.
type XraySource struct {
	ID             string   `json:"id"`
	Installed      bool     `json:"installed"`
	Note           string   `json:"note"`
	Tags           []string `json:"tags"`
	binary, config string
	api            *xuiAPI
	revision       uint64
	Connected      bool `json:"connected,omitempty"`
	Total          int  `json:"total"`
}

func XraySources(base, token string, revision uint64) []XraySource {
	dir := "/usr/local/x-ui/bin"
	ui := XraySource{ID: "3x-ui", binary: dir + "/xray-linux-" + runtime.GOARCH, api: &xuiAPI{base: base, token: token}, revision: revision}
	standalone := XraySource{ID: "standalone", binary: "/usr/local/bin/xray", config: "/usr/local/etc/xray/config.json"}
	if _, err := os.Stat(standalone.binary); os.IsNotExist(err) {
		standalone.binary = "/usr/bin/xray"
		standalone.config = "/etc/xray/config.json"
	}
	return []XraySource{ui, standalone}
}
func validTag(s string) bool {
	return s != "" && len(s) <= 160 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0 && !strings.Contains(s, "://")
}

type object = map[string]any

func nonEmpty(v any) bool { return v != nil && v != "" }
func obj(v any) object    { m, _ := v.(object); return m }

type profile struct {
	cfg         Config
	raw, server object
}

func parseOutbound(source string, o object) (profile, bool) {
	tag, _ := o["tag"].(string)
	stream := obj(o["streamSettings"])
	if !validTag(tag) || o["protocol"] != "vless" || stream["security"] != "reality" || o["proxySettings"] != nil || nonEmpty(obj(stream["sockopt"])["dialerProxy"]) || nonEmpty(o["sendThrough"]) {
		return profile{}, false
	}
	server := obj(o["settings"])
	user := server
	if next, ok := server["vnext"].([]any); ok {
		if len(next) != 1 {
			return profile{}, false
		}
		server = obj(next[0])
		users, _ := server["users"].([]any)
		if len(users) != 1 {
			return profile{}, false
		}
		user = obj(users[0])
	}
	id, _ := user["id"].(string)
	host, _ := server["address"].(string)
	port, _ := server["port"].(float64)
	if raw, ok := server["port"].(string); ok {
		n, err := strconv.ParseUint(raw, 10, 16)
		if err != nil {
			return profile{}, false
		}
		port = float64(n)
		server["port"] = port
	}
	sni, _ := obj(stream["realitySettings"])["serverName"].(string)
	if id == "" || sni == "" || port < 1 || port > 65535 || port != float64(int(port)) {
		return profile{}, false
	}
	c := Config{Name: "Xray", Method: "xray", Source: source, Outbound: tag, Host: host, Port: int(port), SNI: sni}
	switch stream["network"] {
	case nil, "", "tcp", "raw":
		c.Kind = "vless"
		if user["flow"] == "xtls-rprx-vision" {
			c.Kind = "vless-vision"
		}
	case "grpc":
		c.Kind = "grpc"
	case "xhttp", "splithttp":
		c.Kind = "xhttp"
	default:
		return profile{}, false
	}
	if c.Validate() != nil {
		return profile{}, false
	}
	return profile{c, o, server}, true
}
func (s *XraySource) inspect(ctx context.Context, want string) profile {
	s.Tags = []string{}
	info, err := os.Stat(s.binary)
	s.Installed = err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode().Perm()&0111 != 0)
	if !s.Installed && s.api == nil {
		s.Note = "Xray-core не найден или недоступен"
		return profile{}
	}
	p := s.readProfiles(ctx, want, nil)
	if !s.Installed && len(s.Tags) > 0 {
		s.Note = "API 3x-ui доступен, но нет доступа к локальному бинарнику Xray из 3x-ui"
	}
	return p
}
func (s *XraySource) readProfiles(ctx context.Context, want string, collect func(profile)) profile {
	s.Tags = []string{}
	s.Total = 0
	s.Connected = false
	var doc struct{ Outbounds []object }
	if s.api != nil {
		var err error
		doc.Outbounds, err = s.api.fetch(ctx)
		if err != nil {
			s.Note = err.Error()
			return profile{}
		}
	} else {
		file, err := os.Open(s.config)
		if err != nil {
			s.Note = "Нет доступа к конфигурации. Проверьте путь и права zefir-hub"
			return profile{}
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, maxXrayConfig+1))
		if err != nil || len(data) > maxXrayConfig || json.Unmarshal(data, &doc) != nil {
			s.Note = "Не удалось прочитать конфигурацию Xray"
			return profile{}
		}
	}
	s.Connected = true
	s.Total = len(doc.Outbounds)
	counts := map[string]int{}
	for _, o := range doc.Outbounds {
		tag, _ := o["tag"].(string)
		counts[tag]++
	}
	var selected profile
	for _, o := range doc.Outbounds {
		p, ok := parseOutbound(s.ID, o)
		if !ok || counts[p.cfg.Outbound] != 1 {
			continue
		}
		if collect != nil {
			collect(p)
		}
		s.Tags = append(s.Tags, p.cfg.Outbound)
		if p.cfg.Outbound == want {
			selected = p
		}
	}
	s.Note = ""
	if len(s.Tags) == 0 {
		s.Note = fmt.Sprintf("Получено исходящих: %d. Нет совместимых VLESS REALITY с уникальным тегом, публичным адресом и SNI", s.Total)
	}
	return selected
}
func (s *XraySource) Inspect(ctx context.Context) { s.inspect(ctx, "") }
func (s XraySource) resolve(ctx context.Context, c *Config) (profile, error) {
	p := s.inspect(ctx, c.Outbound)
	if s.Note != "" {
		return profile{}, errors.New(s.Note)
	}
	if p.raw == nil {
		return profile{}, errors.New("исходящее недоступно, обновите список")
	}
	c.Host, c.Port, c.SNI, c.Kind = p.cfg.Host, p.cfg.Port, p.cfg.SNI, p.cfg.Kind
	return p, nil
}
func BindXray(ctx context.Context, c *Config, sources []XraySource) error {
	for _, s := range sources {
		if s.ID == c.Source {
			_, err := s.resolve(ctx, c)
			return err
		}
	}
	return errors.New("выберите источник Xray")
}

const probeHost = "www.gstatic.com"

func probeXray(parent context.Context, socket string, done <-chan struct{}, r *Result) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	r.Note = "Проверочный Xray-core остановлен"
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://"+probeHost+"/generate_204", nil)
	start := time.Now()
	resp, err := transport.RoundTrip(req)
	if resp != nil {
		defer resp.Body.Close()
	}
	select {
	case <-done:
		return
	default:
	}
	if parent.Err() != nil {
		return
	}
	r.Total = 1
	if err != nil || resp.StatusCode != 204 {
		r.State = "down"
		r.Failed = 1
		r.Note = "Нет подтверждения HTTPS 204 через исходящее"
		return
	}
	r.State = "up"
	r.OK = 1
	r.Ms = float64(time.Since(start).Microseconds()) / 1000
	r.Note = "HTTPS 204 через Xray-core"
}
