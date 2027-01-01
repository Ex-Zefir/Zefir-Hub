package checks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Quota combines reservations made by this process with the API's account-wide
// snapshot. Remaining and Credits are -1 when the upstream state isn't known.
type Quota struct {
	Used      int   `json:"used"`
	Budget    int   `json:"budget"`
	Limit     int   `json:"limit"`
	Remaining int   `json:"remaining"`
	Credits   int   `json:"credits"`
	Reset     int64 `json:"reset"` // UNIX seconds
	At        int64 `json:"at"`
}

type Client struct {
	http *http.Client
	api  string
	// Do not block a UI reader or the application lock while waiting for the
	// network. Only the create phase is serialized, not measurement polling.
	create chan struct{}
	slots  chan struct{}
	mu     sync.Mutex
	token  string
	usage  []int64
	quota  Quota
}

var errTransport = errors.New("нет ответа от Globalping")
var errFormat = errors.New("некорректный ответ Globalping")
var errLocal = errors.New("исчерпан локальный часовой бюджет")
var errRemote = errors.New("недостаточно доступных тестов в квоте Globalping")

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func NewClient(token string) *Client {
	c := &Client{
		http:   &http.Client{Timeout: 10 * time.Second, CheckRedirect: noRedirect},
		api:    "https://api.globalping.io/v1",
		create: make(chan struct{}, 1), slots: make(chan struct{}, 10),
	}
	c.SetToken(token)
	return c
}

func (c *Client) SetToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	token = strings.TrimSpace(token)
	if token == c.token && c.quota.Limit != 0 {
		return
	}
	c.token = token
	limit := 250
	if token != "" {
		limit = 500
	}
	c.quota = Quota{Remaining: -1, Credits: -1, Limit: limit, Budget: c.quota.Budget}
}

func (c *Client) prune(now int64) {
	i := 0
	for _, t := range c.usage {
		if t > now-3600 {
			c.usage[i] = t
			i++
		}
	}
	c.usage = c.usage[:i]
}

func (c *Client) Quota() Quota {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(time.Now().Unix())
	q := c.quota
	q.Used = len(c.usage)
	return q
}
func (c *Client) Usage() []int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.prune(time.Now().Unix())
	return append([]int64(nil), c.usage...)
}

// RestoreUsage should be called when loading the persisted panel state.
func (c *Client) RestoreUsage(usage []int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.usage = append([]int64(nil), usage...)
	c.prune(time.Now().Unix())
}

// do does not return URL-bearing errors or remote error bodies. A 304 means
// the previous in-progress response is still current.
func (c *Client) do(ctx context.Context, path, token, etag string, body []byte, dst any) (http.Header, int, error) {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, c.api+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0, errTransport
	}
	req.Header.Set("User-Agent", "Zefir-Hub/1.0")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, 0, errTransport
	}
	defer res.Body.Close()
	code := res.StatusCode
	if code == http.StatusNotModified && etag != "" {
		return res.Header, code, nil
	}
	if code < 200 || code > 299 {
		msg := "ошибка Globalping"
		switch code {
		case 429:
			msg = "лимит Globalping"
		case 401, 403:
			msg = "запрос отклонён Globalping"
		case 422:
			msg = "нет подходящих зондов или цель недоступна для измерений"
		}
		return res.Header, code, fmt.Errorf("%s (HTTP %d)", msg, code)
	}
	const maxBytes = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil || len(raw) > maxBytes || json.Unmarshal(raw, dst) != nil {
		return res.Header, code, errFormat
	}
	return res.Header, code, nil
}

func (c *Client) Refresh(ctx context.Context) error {
	select {
	case c.create <- struct{}{}:
		defer func() { <-c.create }()
	case <-ctx.Done():
		return errTransport
	}
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	return c.refresh(ctx, token)
}

func (c *Client) refresh(ctx context.Context, token string) error {
	var limits struct {
		RateLimit struct {
			Measurements struct {
				Create struct{ Limit, Remaining, Reset int }
			}
		}
		Credits *struct{ Remaining int }
	}
	_, _, err := c.do(ctx, "/limits", token, "", nil, &limits)
	if err != nil {
		return err
	}
	l := limits.RateLimit.Measurements.Create
	if l.Limit <= 0 || l.Remaining < 0 || l.Remaining > l.Limit || l.Reset < 0 {
		return errFormat
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if token != c.token {
		return errTransport
	}
	q := &c.quota
	q.At = time.Now().Unix()
	q.Reset = q.At + int64(l.Reset)
	q.Limit, q.Remaining, q.Credits = l.Limit, l.Remaining, -1
	if limits.Credits != nil {
		q.Credits = limits.Credits.Remaining
	}
	return nil
}

// buildRequest maintains an allow-list. The client's name, link, credentials,
// path, subscription URL, profile and other private metadata are never serialized.
func buildRequest(cfg Config, region string) ([]byte, error) {
	loc, ok := parseRegion(region, cfg.Probes)
	if !ok {
		return nil, errors.New("некорректная группа точек")
	}
	kind := "ping"
	opts := map[string]any{"port": cfg.Port, "protocol": "TCP", "packets": 3}
	if cfg.Method == "https" {
		kind = "http"
		req := map[string]string{"method": "HEAD"}
		if cfg.SNI != "" && cfg.SNI != cfg.Host {
			req["host"] = cfg.SNI
		}
		opts = map[string]any{"port": cfg.Port, "protocol": "HTTPS", "request": req}
	}
	return json.Marshal(map[string]any{
		"type": kind, "target": cfg.Host, "timeout": 10,
		"locations": []location{loc}, "measurementOptions": opts,
	})
}

var safeID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func (c *Client) start(ctx context.Context, cfg Config, region string, budget int, allowPaid bool) (string, error) {
	body, err := buildRequest(cfg, region)
	if err != nil {
		return "", err
	}
	select {
	case c.create <- struct{}{}:
		defer func() { <-c.create }()
	case <-ctx.Done():
		return "", errTransport
	}
	c.mu.Lock()
	now := time.Now().Unix()
	c.prune(now)
	c.quota.Budget = budget
	if budget <= 0 || len(c.usage)+cfg.Probes > budget {
		c.mu.Unlock()
		return "", errLocal
	}
	token := c.token
	q := c.quota
	c.mu.Unlock()
	// Authenticated requests may spend credits automatically. Recheck the
	// upstream free balance immediately before each POST when spend is disabled.
	if q.At == 0 || q.Reset <= now || q.At < now-60 || token != "" && !allowPaid {
		if err := c.refresh(ctx, token); err != nil {
			return "", err
		}
	}
	c.mu.Lock()
	if token != c.token {
		c.mu.Unlock()
		return "", errTransport
	}
	remaining := c.quota.Remaining
	if remaining < cfg.Probes && (!allowPaid || c.quota.Credits < cfg.Probes-remaining) {
		c.mu.Unlock()
		return "", errRemote
	}
	if remaining < cfg.Probes {
		c.quota.Credits -= cfg.Probes - remaining
	}
	c.quota.Remaining = max(remaining-cfg.Probes, 0)
	now = time.Now().Unix()
	// Reserve before transmission. Network errors may occur after the API
	// accepts a measurement. We deliberately don't retry that POST.
	for i := 0; i < cfg.Probes; i++ {
		c.usage = append(c.usage, now)
	}
	c.mu.Unlock()
	var created struct{ ID string }
	headers, code, err := c.do(ctx, "/measurements", token, "", body, &created)
	c.mu.Lock()
	if token == c.token {
		if code == 429 {
			c.quota.Remaining = 0
		}
		if n, e := strconv.Atoi(headers.Get("X-RateLimit-Remaining")); e == nil && n >= 0 {
			c.quota.Remaining = min(n, c.quota.Remaining)
		}
		if n, e := strconv.Atoi(headers.Get("X-Credits-Remaining")); e == nil && n >= 0 {
			c.quota.Credits = n
		}
	}
	c.mu.Unlock()
	if err != nil {
		return "", err
	}
	if !safeID.MatchString(created.ID) {
		return "", errFormat
	}
	return created.ID, nil
}

type taskResult struct {
	Status        string
	FailureSource string
	Stats         *struct {
		Total, Rcv int
		Avg        float64
	}
	TLS *struct {
		Authorized          bool
		Protocol, ExpiresAt string
	}
	Timings json.RawMessage
}
type measurement struct {
	Status  string
	Results []struct{ Result taskResult }
}

// Count only conclusive outcomes. An absent, offline or failed probe is
// independent of service reachability. Raw diagnostic output isn't parsed.
func assess(m measurement, region, method string, n int) Result {
	r := Result{Region: region, At: time.Now().Unix(), Total: n, State: "unknown"}
	if m.Status != "finished" || len(m.Results) > n {
		r.Note = errFormat.Error()
		return r
	}
	for _, item := range m.Results {
		t := item.Result
		if t.Status == "offline" || t.Status == "in-progress" || t.FailureSource == "internal" || t.FailureSource == "resolver" {
			continue
		}
		if method == "https" && t.TLS != nil && t.TLS.Protocol != "" {
			r.OK++
			if t.TLS.Authorized {
				r.Trusted++
			}
			if r.TLS == "" {
				r.TLS = t.TLS.Protocol
			} else if r.TLS != t.TLS.Protocol {
				r.TLS = "TLS"
			}
			if d, e := time.Parse(time.RFC3339, t.TLS.ExpiresAt); e == nil {
				date := d.UTC().Format("2006-01-02")
				if r.Expires == "" || date < r.Expires {
					r.Expires = date
				}
			}
			var tm struct{ Total, TCP, TLS, DNS float64 }
			if json.Unmarshal(t.Timings, &tm) == nil {
				if tm.Total > 0 {
					r.Ms += tm.Total
				} else {
					r.Ms += tm.TCP + tm.TLS + tm.DNS
				}
			}
		} else if method == "tcp" && t.Status == "finished" && t.Stats != nil && t.Stats.Total > 0 {
			if t.Stats.Rcv > 0 {
				r.OK++
				r.Ms += t.Stats.Avg
			} else {
				r.Failed++
			}
		} else if t.FailureSource == "target" {
			r.Failed++
		}
	}
	if r.OK > 0 {
		r.Ms = rounded(r.Ms / float64(r.OK))
	}
	switch {
	case r.Failed > n/2:
		r.State = "down"
	case r.OK == n:
		r.State = "up"
	case r.OK > n/2 || r.Failed+r.OK == n:
		r.State = "partial"
	}
	if r.OK+r.Failed < n {
		r.Note = "не все зонды предоставили данные"
	}
	if method == "https" && r.Trusted < r.OK {
		if r.Note != "" {
			r.Note += ". "
		}
		r.Note += "есть недоверенный сертификат"
	}
	return r
}

func (c *Client) probe(ctx context.Context, cfg Config, region string, budget int, allowPaid bool) (Result, error) {
	var empty Result
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return empty, errTransport
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	id, err := c.start(ctx, cfg, region, budget, allowPaid)
	if err != nil {
		return empty, err
	}
	tag := ""
	for {
		var m measurement
		h, code, err := c.do(ctx, "/measurements/"+id, "", tag, nil, &m)
		if err != nil {
			return empty, err
		}
		if code != http.StatusNotModified {
			if m.Status != "in-progress" {
				return assess(m, region, cfg.Method, cfg.Probes), nil
			}
			tag = h.Get("ETag")
		}
		select {
		case <-ctx.Done():
			return empty, errTransport
		case <-time.After(750 * time.Millisecond):
		}
	}
}

// Check measures each group independently, so a response from one region
// cannot mask an outage elsewhere. Always call Apply even for "unknown".
func (c *Client) Check(ctx context.Context, cfg Config, budget int, allowPaid bool) []Result {
	if err := cfg.Validate(); err != nil {
		return []Result{{State: "unknown", Note: err.Error(), At: time.Now().Unix()}}
	}
	if cfg.Method == "xray" {
		return []Result{{State: "unknown", Note: "Требуется локальная проверка Xray-core", At: time.Now().Unix()}}
	}
	out := make([]Result, len(cfg.Regions))
	var wg sync.WaitGroup
	for i, region := range cfg.Regions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := c.probe(ctx, cfg, region, budget, allowPaid)
			if err != nil {
				r = Result{Region: region, Total: cfg.Probes, State: "unknown", Note: err.Error(), At: time.Now().Unix()}
			}
			out[i] = r
		}()
	}
	wg.Wait()
	return out
}
