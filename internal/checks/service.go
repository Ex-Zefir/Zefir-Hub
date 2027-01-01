// Package checks monitors the public network surface of a service via Globalping.
// Config is deliberately limited to public measurement inputs and local metadata.
package checks

import (
	"errors"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Config struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Host     string   `json:"host"`
	Port     int      `json:"port"`
	Method   string   `json:"method"`
	Source   string   `json:"source,omitempty"`
	Outbound string   `json:"outbound,omitempty"`
	SNI      string   `json:"sni"`
	Interval int      `json:"interval"`
	Probes   int      `json:"probes"`
	Regions  []string `json:"regions"`
	Public   bool     `json:"public"`
	Paused   bool     `json:"paused"`
}

type Service struct {
	ID string `json:"id"`
	Config
	Last    int64    `json:"last"`
	Results []Result `json:"results"`
	History []Sample `json:"history"`
}

type Result struct {
	Region   string  `json:"region"`
	State    string  `json:"state"`
	Note     string  `json:"note,omitempty"`
	OK       int     `json:"ok"`
	Failed   int     `json:"failed"`
	Total    int     `json:"total"`
	Ms       float64 `json:"ms"`
	At       int64   `json:"at"`
	Incident bool    `json:"incident"`
	Since    int64   `json:"since,omitempty"`
	Streak   int     `json:"streak,omitempty"` // Signed consecutive votes: negative = failure.
	TLS      string  `json:"tls,omitempty"`
	Trusted  int     `json:"trusted,omitempty"`
	Expires  string  `json:"expires,omitempty"`
}

type Sample struct {
	At      int64             `json:"at"`
	State   string            `json:"state"`
	Ms      float64           `json:"ms"`
	Regions map[string]string `json:"regions,omitempty"`
}

type Event struct {
	Region string `json:"region"`
	Open   bool   `json:"open"`
}

func Label(state string) string {
	switch state {
	case "up":
		return "Сеть доступна"
	case "down":
		return "Сеть недоступна"
	case "partial":
		return "Частичная доступность"
	default:
		return "Нет данных"
	}
}

// Deny non-public and special-use ranges, including IPv6 translation mechanisms.
// A separate check on the actual resolved IP is mandatory for subscription downloads.
var special = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}
var globalV6 = netip.MustParsePrefix("2000::/3")

func publicIP(a netip.Addr) bool {
	a = a.Unmap()
	if a.Zone() != "" || !a.IsGlobalUnicast() || a.IsPrivate() || a.Is6() && !globalV6.Contains(a) {
		return false
	}
	for _, p := range special {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

var labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var tldRE = regexp.MustCompile(`^([a-z]{2,63}|xn--[a-z0-9-]+)$`)

func domain(s string) bool {
	if len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	last := labels[len(labels)-1]
	if len(labels) < 2 || !tldRE.MatchString(last) {
		return false
	}
	switch last {
	case "localhost", "local", "internal", "home", "lan", "arpa", "test", "invalid", "onion", "corp":
		return false
	}
	for _, l := range labels {
		if !labelRE.MatchString(l) {
			return false
		}
	}
	return true
}
func clean(s string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), ".")) }

type location struct {
	Country string   `json:"country"`
	Tags    []string `json:"tags,omitempty"`
	ASN     uint32   `json:"asn,omitempty"`
	City    string   `json:"city,omitempty"`
	Limit   int      `json:"limit"`
}

var ccRE = regexp.MustCompile(`^[A-Z]{2}$`)
var cityRE = regexp.MustCompile(`^[A-Z][A-Z .'-]{0,48}$`)

func parseRegion(s string, n int) (location, bool) {
	parts := strings.Split(s, "+")
	if len(parts) > 3 || !ccRE.MatchString(parts[0]) {
		return location{}, false
	}
	l := location{Country: parts[0], Limit: n}
	if l.Country == "RU" {
		l.Tags = []string{"eyeball-network"}
	}
	for _, p := range parts[1:] {
		if len(p) >= 3 && strings.HasPrefix(p, "AS") && p[2] >= '0' && p[2] <= '9' {
			asn, err := strconv.ParseUint(p[2:], 10, 32)
			if err != nil || asn == 0 || l.ASN != 0 {
				return location{}, false
			}
			l.ASN = uint32(asn)
		} else if l.City == "" && cityRE.MatchString(p) {
			l.City = p
		} else {
			return location{}, false
		}
	}
	return l, true
}

func (c *Config) Validate() error {
	c.Name = strings.TrimSpace(c.Name)
	if c.Name == "" || !utf8.ValidString(c.Name) || utf8.RuneCountInString(c.Name) > 80 || strings.IndexFunc(c.Name, unicode.IsControl) >= 0 || strings.Contains(c.Name, "://") {
		return errors.New("укажите название до 80 символов без ссылок")
	}
	c.Host = clean(c.Host)
	c.SNI = clean(c.SNI)
	if strings.HasPrefix(c.Host, "[") && strings.HasSuffix(c.Host, "]") && strings.Contains(c.Host, ":") {
		c.Host = c.Host[1 : len(c.Host)-1]
	}
	if a, e := netip.ParseAddr(c.Host); e == nil && publicIP(a) {
		c.Host = a.Unmap().String()
	} else if !domain(c.Host) {
		return errors.New("нужен публичный IP или домен в ASCII без пути и параметров")
	}
	if c.SNI != "" && !domain(c.SNI) {
		return errors.New("SNI должен быть публичным доменным именем")
	}
	c.Kind = strings.ToLower(strings.TrimSpace(c.Kind))
	switch c.Kind {
	case "vless", "vless-vision", "grpc", "xhttp", "mt-ee", "mt-dd", "mt", "web":
	default:
		return errors.New("выберите поддерживаемый тип сервиса")
	}
	c.Method = strings.ToLower(strings.TrimSpace(c.Method))
	if c.Method == "" {
		c.Method = "tcp"
		if c.Kind == "web" {
			c.Method = "https"
		}
	}
	if c.Method == "xray" {
		if (c.Source != "3x-ui" && c.Source != "standalone") || !validTag(c.Outbound) || (c.Kind != "vless" && c.Kind != "vless-vision" && c.Kind != "grpc" && c.Kind != "xhttp") {
			return errors.New("выберите исходящее VLESS REALITY")
		}
		c.Probes = 1
		c.Regions = nil
	} else if (c.Method != "tcp" && c.Method != "https") || c.Source != "" || c.Outbound != "" {
		return errors.New("проверьте метод и источник проверки")
	}
	if c.Kind == "web" && c.Method != "https" {
		return errors.New("для Telegram WEB выберите HTTPS")
	}
	if (c.Kind == "mt" || c.Kind == "mt-dd") && c.Method != "tcp" {
		return errors.New("для классического MTProxy и dd выберите TCP")
	}
	if c.Port == 0 {
		c.Port = 443
	}
	if c.Port < 1 || c.Port > 65535 {
		return errors.New("порт вне диапазона 1–65535")
	}
	if c.Interval == 0 {
		c.Interval = 20
	}
	if c.Probes == 0 {
		c.Probes = 3
	}
	if c.Probes < 1 || c.Probes > 50 || c.Interval < 1 || c.Interval > 1440 {
		return errors.New("укажите 1–50 точек и интервал от 1 до 1440 минут")
	}
	if c.Method == "xray" {
		return nil
	}
	if len(c.Regions) == 0 {
		c.Regions = []string{"RU"}
	}
	if len(c.Regions) > 8 {
		return errors.New("до восьми групп точек на сервис")
	}
	regions := make([]string, 0, len(c.Regions))
	seen := map[locationKey]bool{}
	for _, r := range c.Regions {
		s := strings.ToUpper(strings.TrimSpace(r))
		loc, ok := parseRegion(s, c.Probes)
		if !ok {
			return errors.New("укажите страну, при желании ASN и город, например RU+AS123+Moscow")
		}
		k := locationKey{loc.Country, loc.ASN, loc.City}
		if seen[k] {
			return errors.New("повторная группа точек")
		}
		seen[k] = true
		regions = append(regions, s)
	}
	c.Regions = regions
	return nil
}

type locationKey struct {
	country string
	asn     uint32
	city    string
}

// Estimate is the maximum scheduled probes in a rolling hour, excluding manual runs.
func (c Config) Estimate() int {
	if c.Method == "xray" || c.Paused || c.Interval <= 0 {
		return 0
	}
	return ((60 + c.Interval - 1) / c.Interval) * c.Probes * len(c.Regions)
}

func Duplicate(c Config, existing []Service) bool {
	for _, s := range existing {
		if c.Method == "xray" {
			if s.Method == "xray" && s.Source == c.Source && s.Outbound == c.Outbound {
				return true
			}
			continue
		}
		if s.Host == c.Host && s.Port == c.Port && s.Kind == c.Kind && s.SNI == c.SNI && s.Method == c.Method {
			return true
		}
	}
	return false
}

func (s Service) State() string {
	if len(s.Results) == 0 {
		return "unknown"
	}
	first := s.Results[0].State
	for _, r := range s.Results[1:] {
		if r.State != first {
			return "partial"
		}
	}
	return first
}

func (s Service) Mean() float64 {
	var total float64
	n := 0
	for _, r := range s.Results {
		total += float64(r.OK) * r.Ms
		n += r.OK
	}
	if n == 0 {
		return 0
	}
	return rounded(total / float64(n))
}

func rounded(x float64) float64 { return float64(int64(x*10+0.5)) / 10 }

// Apply tracks each location separately. Missing data breaks a run, never clears an alarm.
// The calling store must serialize Apply and keep at most one check in flight per service.
func (s *Service) Apply(results []Result, days int) []Event {
	if len(results) == 0 {
		return nil
	}
	before := make(map[string]Result, len(s.Results))
	for _, r := range s.Results {
		before[r.Region] = r
	}
	events := []Event{}
	next := make([]Result, 0, len(results))
	last := s.Last
	for _, r := range results {
		prev := before[r.Region]
		r.Incident, r.Since = prev.Incident, prev.Since
		r.Streak = 0
		if r.Total > 0 && r.Failed > r.Total/2 {
			r.Streak = max(-2, min(prev.Streak, 0)-1)
			if r.Streak == -2 && !r.Incident {
				r.Incident = true
				r.Since = r.At
				events = append(events, Event{Region: r.Region, Open: true})
			}
		} else if r.Total > 0 && r.OK > r.Total/2 {
			r.Streak = min(2, max(prev.Streak, 0)+1)
			if r.Streak == 2 && r.Incident {
				r.Incident = false
				r.Since = 0
				events = append(events, Event{Region: r.Region})
			}
		}
		next = append(next, r)
		last = max(last, r.At)
	}
	s.Results = next
	s.Last = last
	point := Sample{At: last, State: s.State(), Ms: s.Mean()}
	if len(next) > 1 {
		point.Regions = make(map[string]string, len(next))
		for _, r := range next {
			point.Regions[r.Region] = r.State
		}
	}
	cutoff := last - 86400*int64(max(days, 1))
	history := s.History
	for len(history) > 0 && history[0].At < cutoff {
		history = history[1:]
	}
	s.History = append(history, point)
	return events
}
