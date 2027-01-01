package checks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestXraySelection(t *testing.T) {
	dir := t.TempDir()
	s := XraySource{ID: "standalone", binary: filepath.Join(dir, "xray.exe"), config: filepath.Join(dir, "config.json")}
	if err := os.WriteFile(s.binary, nil, 0700); err != nil {
		t.Fatal(err)
	}
	const config = `{"inbounds":[{"secret":"not-for-check"}],"outbounds":[
 {"tag":"direct","protocol":"freedom"},
 {"tag":"Berlin","protocol":"vless","settings":{"vnext":[{"address":"edge.example.org","port":443,"users":[{"id":"sensitive","flow":"xtls-rprx-vision"}]}]},"streamSettings":{"security":"reality","network":"raw","realitySettings":{"serverName":"www.example.org"}}},
 {"tag":"Paris","protocol":"vless","settings":{"address":"other.example.org","port":8443,"id":"another-secret"},"streamSettings":{"security":"reality","network":"xhttp","realitySettings":{"serverName":"www.example.org"}}}
 ]}`
	write := func(data string) {
		if err := os.WriteFile(s.config, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(config)
	s.Inspect(context.Background())
	if !reflect.DeepEqual(s.Tags, []string{"Berlin", "Paris"}) {
		t.Fatalf("%+v", s)
	}
	c := Config{Name: "Test", Method: "xray", Source: s.ID, Outbound: "Berlin"}
	p, err := s.resolve(context.Background(), &c)
	if err != nil || c.Validate() != nil || c.Kind != "vless-vision" || c.Host != "edge.example.org" || c.Estimate() != 0 {
		t.Fatal(c, err)
	}
	view, _ := json.Marshal([]any{c, s})
	if strings.Contains(string(view), "sensitive") || strings.Contains(string(view), "secret") || strings.Contains(string(view), "config.json") {
		t.Fatal("secret leaked")
	}
	p.server["address"] = "1.1.1.1"
	rendered := string(renderXray("/tmp", []profile{p}))
	if !strings.Contains(rendered, "1.1.1.1") || !strings.Contains(rendered, "sensitive") || strings.Contains(rendered, "another-secret") || strings.Contains(rendered, "not-for-check") || strings.Contains(rendered, "edge.example.org") {
		t.Fatal("incorrect outbound isolation")
	}
	if r := NewClient("").Check(context.Background(), c, 100, false); len(r) != 1 || r[0].State != "unknown" {
		t.Fatal("unexpected external probe")
	}
	write(strings.Replace(config, "Paris", "Berlin", 1))
	if _, e := s.resolve(context.Background(), &c); e == nil {
		t.Fatal("ambiguous tag")
	}
	write(strings.Replace(config, "edge.example.org", "127.0.0.1", 1))
	if _, e := s.resolve(context.Background(), &c); e == nil {
		t.Fatal("private target")
	}
	write(config)
	c.Outbound = "Paris"
	if _, e := s.resolve(context.Background(), &c); e != nil || c.Kind != "xhttp" || c.Port != 8443 {
		t.Fatal("flat config")
	}
	c.Method = "tcp"
	if c.Validate() == nil {
		t.Fatal("outbound sent to Globalping")
	}
}
