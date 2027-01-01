package checks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"
	"unicode"
)

// Only local operator-managed files are accepted. Never accept executable
// paths or raw outbound objects from an API request.
type XraySource struct {
	ID             string   `json:"id"`
	Installed      bool     `json:"installed"`
	Note           string   `json:"note"`
	Tags           []string `json:"tags"`
	binary, config string
}

func XraySources() []XraySource {
	dir := "/usr/local/x-ui/bin"
	ui := XraySource{ID: "3x-ui", binary: dir + "/xray-linux-" + runtime.GOARCH, config: dir + "/config.json"}
	if _, err := os.Stat(exportPath); !os.IsNotExist(err) {
		ui.config = exportPath
	}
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
func (s *XraySource) inspect(want string) profile {
	s.Tags = []string{}
	info, err := os.Stat(s.binary)
	s.Installed = err == nil
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
		s.Note = "Xray-core не найден или недоступен"
		if s.ID == "3x-ui" {
			if _, e := os.Stat("/usr/local/x-ui/x-ui"); e == nil || os.IsPermission(e) || os.IsPermission(err) {
				s.Installed = true
				s.Note = "3x-ui обнаружен, нет доступа к его Xray-core"
			}
		}
		return profile{}
	}
	return s.readProfiles(want, nil)
}
func (s *XraySource) readProfiles(want string, collect func(profile)) profile {
	file, err := os.Open(s.config)
	if err != nil {
		s.Note = "Нет доступа к конфигурации. Проверьте путь и права zefir-hub"
		if s.ID == "3x-ui" {
			s.Note = "3x-ui обнаружен. Для закрытой конфигурации выполните на VPS панели sudo /usr/local/bin/zefir-hub sync-3x-ui"
		}
		return profile{}
	}
	defer file.Close()
	const limit = 32 << 20
	var doc struct{ Outbounds []object }
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, &doc) != nil {
		s.Note = "Не удалось прочитать конфигурацию Xray"
		return profile{}
	}
	s.Tags = []string{}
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
		s.Note = "Нет подходящих исходящих VLESS REALITY с уникальным тегом"
	}
	return selected
}
func (s *XraySource) Inspect() { s.inspect("") }
func (s XraySource) resolve(c *Config) (profile, error) {
	p := s.inspect(c.Outbound)
	if s.Note != "" {
		return profile{}, errors.New(s.Note)
	}
	if p.raw == nil {
		return profile{}, errors.New("исходящее недоступно, обновите список")
	}
	c.Host, c.Port, c.SNI, c.Kind = p.cfg.Host, p.cfg.Port, p.cfg.SNI, p.cfg.Kind
	return p, nil
}
func BindXray(c *Config) error {
	for _, s := range XraySources() {
		if s.ID == c.Source {
			_, err := s.resolve(c)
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
