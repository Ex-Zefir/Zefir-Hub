package checks

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func baseConfig() Config {
	return Config{Name: "Север", Host: "Edge.Example.org.", Kind: "vless-vision"}
}

func TestDefaultsAndValidation(t *testing.T) {
	c := baseConfig()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Host != "edge.example.org" || c.Port != 443 || c.Method != "tcp" || c.Estimate() != 9 || !reflect.DeepEqual(c.Regions, []string{"RU"}) {
		t.Fatal(c)
	}
	c.Interval = 7
	c.Regions = []string{"RU", "de", "RU+AS123+Moscow"}
	if err := c.Validate(); err != nil || c.Estimate() != 81 {
		t.Fatal(c, err)
	}
	c.Paused = true
	if c.Estimate() != 0 {
		t.Fatal("paused check has cost")
	}
	for _, edit := range []func(*Config){
		func(c *Config) { c.Regions = []string{"RU+AS123+Moscow", "RU+moscow+as123"} },
		func(c *Config) { c.Regions = []string{"RU+AS0"} },
		func(c *Config) { c.Regions = []string{"RU+"} },
		func(c *Config) { c.Regions = []string{"RU+AS42+AS43"} },
		func(c *Config) { c.Kind = "web"; c.Method = "tcp" },
		func(c *Config) { c.Kind = "mt-dd"; c.Method = "https" },
		func(c *Config) { c.Probes = 51 },
		func(c *Config) { c.Probes = -1 },
		func(c *Config) { c.Interval = 1441 },
		func(c *Config) { c.Port = 65536 },
		func(c *Config) { c.SNI = "user:pass@example.org" },
		func(c *Config) { c.Name = "vless://secret" },
		func(c *Config) { c.Name = "a\nb" },
		func(c *Config) { c.Kind = "unsupported" },
	} {
		c := baseConfig()
		edit(&c)
		if e := c.Validate(); e == nil {
			t.Fatal("accepted invalid", c)
		}
	}
}

func TestIncidentVoteAndHistory(t *testing.T) {
	s := Service{History: []Sample{{At: 300}}}
	down := Result{State: "down", Total: 3, OK: 1, Failed: 2, Ms: 81, Region: "RU"}
	up := Result{State: "up", Total: 3, OK: 3, Region: "RU", Ms: 30}
	missing := Result{State: "unknown", Total: 3, Region: "RU"}
	control := up
	control.Region = "DE"
	now := int64(100000)
	for i, phase := range []struct {
		r          Result
		alarm      bool
		transition string
	}{
		{down, false, ""}, {missing, false, ""}, {down, false, ""}, {down, true, "open"}, {down, true, ""},
		{missing, true, ""}, {up, true, ""}, {missing, true, ""}, {up, true, ""}, {up, false, "close"}, {up, false, ""},
	} {
		now += 1200
		r := phase.r
		r.At = now
		control.At = now
		events := s.Apply([]Result{r, control}, 1)
		if s.Last != now || len(s.History) != i+1 || s.Results[0].Incident != phase.alarm {
			t.Fatalf("step %d: %+v", i, s)
		}
		if s.Results[1].Incident || s.History[i].Regions["DE"] != "up" || s.History[i].Regions["RU"] != r.State {
			t.Fatalf("status from wrong region %+v", s)
		}
		if phase.transition == "" && len(events) != 0 {
			t.Fatal("unexpected event", events)
		}
		if phase.transition != "" && (len(events) != 1 || events[0].Region != "RU" || events[0].Open != (phase.transition == "open")) {
			t.Fatal("bad transition", events)
		}
		if r.State == "down" && (s.Mean() != 42.8 || s.State() != "partial") {
			t.Fatal("bad aggregate", s.Mean(), s.State())
		}
		if phase.alarm && s.Results[0].Since == 0 {
			t.Fatal("missing timestamp")
		}
		// Serialize just like a panel restart between cycles.
		b, e := json.Marshal(s)
		if e != nil {
			t.Fatal(e)
		}
		s = Service{}
		if e = json.Unmarshal(b, &s); e != nil {
			t.Fatal(e)
		}
	}
}

func TestImportSecretsNeverSaved(t *testing.T) {
	secret := strings.Repeat("a", 32)
	lines := []string{
		"vless://private-id@one.example.org:8443?security=reality&type=tcp&flow=xtls-rprx-vision&sni=front.example.org&pbk=private-key#private-name",
		"vless://private-id@one.example.org:443?security=reality&type=raw",
		"vless://private-id@one.example.org:443?security=reality&type=grpc&serviceName=private-name",
		"vless://private-id@one.example.org:443?security=reality&type=xhttp&path=%2Fprivate-path",
		"tg://proxy?server=two.example.org&port=443&secret=ee" + secret + hex.EncodeToString([]byte("private.domain.org")),
		"https://t.me/proxy?server=two.example.org&port=443&secret=dd" + secret,
		"tg://proxy?server=two.example.org&port=443&secret=" + secret,
		"tg://webproxy?server=three.example.org%2Fprivate-path&secret=" + secret,
		"https://t.me/webproxy?server=three.example.org&secret=" + secret,
		"unknown://private-credential",
		"vless://private-id@localhost:443",
	}
	raw := strings.Join(lines, "\r\n")
	for _, in := range []string{raw, base64.StdEncoding.EncodeToString([]byte(raw)), base64.RawURLEncoding.EncodeToString([]byte(raw))} {
		out, err := ImportText(in, nil)
		if err != nil || len(out.Items) != 8 || len(out.Skipped) != 3 {
			t.Fatalf("%v items=%d skipped=%v", err, len(out.Items), out.Skipped)
		}
		for i, kind := range []string{"vless-vision", "vless", "grpc", "xhttp", "mt-ee", "mt-dd", "mt", "web"} {
			c := out.Items[i]
			if c.Kind != kind || c.Public {
				t.Fatal("wrong kind or publication", c)
			}
		}
		if out.Items[7].Method != "https" || out.Items[0].Port != 8443 || out.Items[0].SNI != "front.example.org" {
			t.Fatal(out.Items)
		}
		b, _ := json.Marshal(out)
		if strings.Contains(string(b), "private") || strings.Contains(string(b), secret) {
			t.Fatal("secret retained in preview")
		}
		dup, err := ImportText(lines[0], []Service{{Config: out.Items[0]}})
		if err != nil || len(dup.Items) != 0 || len(dup.Skipped) != 1 {
			t.Fatal("did not detect duplicate")
		}
	}
	// HTTPS Telegram links must not cause a network fetch.
	if out, err := ImportText(lines[5], nil); err != nil || len(out.Items) != 1 || out.Items[0].Kind != "mt-dd" {
		t.Fatal(err, out)
	}
	if _, err := ImportText("https://example.org/private", nil); err == nil {
		t.Fatal("text mode accepted URL")
	}
}

func TestImportInvalid(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 55; i++ {
		fmt.Fprintf(&b, "vless://x@one.example.org:%d\n", i+5000)
	}
	out, err := ImportText(b.String(), nil)
	if err != nil || len(out.Items) != 50 || len(out.Skipped) != 5 {
		t.Fatal("capacity", err)
	}
	for _, s := range []string{"https://t.me/proxy?server=example.org&port=0", "tg://proxy?server=example.org&port=123&secret=ff", "vless://x@one.example.org:65536", "vless://x@one.example.org:443?type=ws", "tg://webproxy?server=invalid", "%%%invalid", strings.Repeat("q", maxInput+1)} {
		out, _ := ImportText(s, nil)
		if len(out.Items) > 0 {
			t.Fatal(out)
		}
	}
}

func TestNoPrivateSubscriptionEndpoints(t *testing.T) {
	ctx := context.Background()
	for _, host := range []string{"127.0.0.1", "0.0.0.0", "10.5.0.1", "100.64.1.1", "[::1]", "[fe80::1]", "[fc01::3]", "[::ffff:192.168.0.1]", "169.254.169.254", "168.63.129.16", "[64:ff9b::a00:1]", "[2002:7f00:1::]", "192.0.2.1", "198.19.0.1", "127.1", "0x7f000001", "localhost", "svc.internal", "local.home.arpa", "foo.local"} {
		u, err := url.Parse("https://" + host + "/private")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := subscriptionAddress(ctx, u); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal("not denied", host)
		}
		c := baseConfig()
		c.Host = host
		if c.Validate() == nil {
			t.Fatal("accepted special IP", host)
		}
	}
	for _, raw := range []string{"http://1.1.1.1", "https://user:pass@1.1.1.1", "https://1.1.1.1:8080", "https://1.1.1.1/#private"} {
		u, _ := url.Parse(raw)
		if _, err := subscriptionAddress(ctx, u); err == nil {
			t.Fatal("allowed", raw)
		}
	}
	u, _ := url.Parse("https://1.1.1.1/path")
	if addr, err := subscriptionAddress(ctx, u); err != nil || addr != "1.1.1.1:443" {
		t.Fatal(addr, err)
	}
}
