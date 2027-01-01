package checks

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Preview struct {
	Items   []Config `json:"items"`
	Skipped []string `json:"skipped"`
}

const maxInput = 1 << 20

var errSubscription = errors.New("не удалось загрузить подписку по HTTPS. Можно вставить её содержимое")
var errPrivate = errors.New("подписка должна быть на публичном HTTPS-сервере, порт 443")
var errLink = errors.New("ссылка не поддерживается или содержит некорректные данные")

func telegramHost(h string) bool {
	switch clean(h) {
	case "t.me", "telegram.me", "www.t.me", "www.telegram.me":
		return true
	}
	return false
}

// Resolve once, reject all results on a mixed DNS answer and connect to a
// validated literal. The request keeps the original host for TLS verification.
func subscriptionAddress(ctx context.Context, u *url.URL) (string, error) {
	if u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.Port() != "" && u.Port() != "443" {
		return "", errPrivate
	}
	host := clean(u.Hostname())
	if a, e := netip.ParseAddr(host); e == nil {
		if !publicIP(a) {
			return "", errPrivate
		}
		return net.JoinHostPort(a.String(), "443"), nil
	}
	if !domain(host) || telegramHost(host) {
		return "", errPrivate
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host+".")
	if err != nil || len(ips) == 0 {
		return "", errSubscription
	}
	for _, addr := range ips {
		if !publicIP(addr) {
			return "", errPrivate
		}
	}
	return net.JoinHostPort(ips[0].String(), "443"), nil
}

func subscription(ctx context.Context, u *url.URL) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	addr, err := subscriptionAddress(ctx, u)
	if err != nil {
		return "", err
	}
	t := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
		DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10,
	}
	defer t.CloseIdleConnections()
	client := &http.Client{Transport: t, CheckRedirect: noRedirect}
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return "", errSubscription
	}
	req.Header.Set("Accept", "text/plain, application/octet-stream")
	req.Header.Set("User-Agent", "Zefir-Hub/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return "", errSubscription
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > maxInput {
		return "", errSubscription
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxInput+1))
	if err != nil || len(b) > maxInput {
		return "", errSubscription
	}
	return string(b), nil
}

func unbase64(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	buf, e := base64.RawStdEncoding.DecodeString(s)
	if e == nil {
		return buf, nil
	}
	return base64.RawURLEncoding.DecodeString(s)
}

// Import never persists a credential or uses a display name supplied by a
// subscription. Numbered aliases keep hosts and potentially sensitive URL
// fragments out of public cards. The user can rename cards during preview.
func Import(ctx context.Context, raw string, existing []Service) (Preview, error) {
	return readImport(ctx, raw, existing, true)
}

// ImportText disables network access even if a single HTTPS URL is supplied.
// The HTTPS forms of Telegram links are still parsed locally.
func ImportText(raw string, existing []Service) (Preview, error) {
	return readImport(context.Background(), raw, existing, false)
}

func readImport(ctx context.Context, raw string, existing []Service, fetch bool) (Preview, error) {
	out := Preview{Items: []Config{}, Skipped: []string{}}
	if len(raw) > maxInput {
		return out, errors.New("список больше 1 МиБ")
	}
	raw = strings.TrimPrefix(strings.TrimSpace(raw), "\ufeff")
	if !strings.ContainsAny(raw, "\n\r") && strings.HasPrefix(strings.ToLower(raw), "https://") {
		u, err := url.Parse(raw)
		if err != nil {
			return out, errLink
		}
		if !telegramHost(u.Hostname()) {
			if !fetch {
				return out, errors.New("вставьте содержимое подписки вместо ссылки")
			}
			raw, err = subscription(ctx, u)
			if err != nil {
				return out, err
			}
		}
	}
	if !strings.Contains(raw, "://") && !strings.Contains(raw, "t.me/") {
		data, err := unbase64(strings.TrimSpace(raw))
		if err != nil || !utf8.Valid(data) {
			return out, errLink
		}
		raw = string(data)
	}
	raw = strings.TrimPrefix(strings.TrimSpace(raw), "\ufeff")
	if raw == "" || strings.Count(raw, "\n") >= 1000 {
		return out, errors.New("принимается от 1 до 1000 строк")
	}
	seen := append([]Service(nil), existing...)
	for i, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		skip := func(reason string) {
			out.Skipped = append(out.Skipped, fmt.Sprintf("Строка %d — %s", i+1, reason))
		}
		cfg, err := parseLink(line, len(seen)+1)
		if err != nil {
			skip(err.Error())
			continue
		}
		if Duplicate(cfg, seen) {
			skip("дубликат")
			continue
		}
		if len(seen) >= 50 {
			skip("лимит 50 сервисов")
			continue
		}
		seen = append(seen, Service{Config: cfg})
		out.Items = append(out.Items, cfg)
	}
	return out, nil
}

func parseLink(raw string, index int) (Config, error) {
	var c Config
	if len(raw) > 8192 {
		return c, errLink
	}
	if strings.HasPrefix(raw, "t.me/") || strings.HasPrefix(raw, "telegram.me/") {
		raw = "https://" + raw
	}
	u, e := url.Parse(raw)
	if e != nil {
		return c, errLink
	}
	q, e := url.ParseQuery(u.RawQuery)
	if e != nil {
		return c, errLink
	}
	var port, name string
	switch {
	case u.Scheme == "vless":
		if u.User == nil || u.User.Username() == "" || (q.Get("security") != "" && !strings.EqualFold(q.Get("security"), "reality")) {
			return c, errLink
		}
		c.Host = u.Hostname()
		port = u.Port()
		c.SNI = q.Get("sni")
		name = "VLESS"
		switch strings.ToLower(q.Get("type")) {
		case "tcp", "raw", "":
			c.Kind = "vless"
			if strings.Contains(strings.ToLower(q.Get("flow")), "vision") {
				c.Kind = "vless-vision"
			}
		case "grpc":
			c.Kind = "grpc"
		case "xhttp", "splithttp":
			c.Kind = "xhttp"
		default:
			return c, errors.New("неподдерживаемый транспорт VLESS")
		}
	case u.Scheme == "tg" || (u.Scheme == "https" && telegramHost(u.Hostname())):
		action := strings.Trim(u.Path, "/")
		if u.Scheme == "tg" {
			action = u.Hostname()
		}
		c.Host = q.Get("server")
		port = q.Get("port")
		if u.User != nil {
			return c, errLink
		}
		switch action {
		case "webproxy":
			// The optional base path and carrier secret are private. Only the
			// unprivileged HTTPS root of this domain is monitored.
			c.Host, _, _ = strings.Cut(c.Host, "/")
			if port != "" && port != "443" || !domain(clean(c.Host)) {
				return c, errLink
			}
			c.Kind = "web"
			name = "Telegram WEB"
		case "proxy":
			name = "MTProxy"
			if port == "" {
				return c, errLink
			}
			secret := q.Get("secret")
			b, err := hex.DecodeString(secret)
			if err != nil {
				b, err = unbase64(secret)
			}
			if err != nil {
				return c, errLink
			}
			switch {
			case len(b) == 16:
				c.Kind = "mt"
			case len(b) == 17 && b[0] == 0xdd:
				c.Kind = "mt-dd"
			case len(b) > 17 && b[0] == 0xee:
				c.Kind = "mt-ee"
				// A public SNI can be entered separately for optional HTTPS tests.
				// Never derive a field that will be published from a proxy secret.
			default:
				return c, errLink
			}
		default:
			return c, errLink
		}
	default:
		return c, errLink
	}
	if port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 {
			return c, errLink
		}
		c.Port = int(p)
	}
	c.Name = fmt.Sprintf("%s %02d", name, index)
	err := c.Validate()
	return c, err
}
