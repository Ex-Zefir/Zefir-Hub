package checks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedXray(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	makeConfig := func(id string) {
		var out []object
		for _, tag := range []string{"a", "b", "c"} {
			out = append(out, object{"tag": tag, "protocol": "vless", "settings": object{"id": id, "address": "1.1.1.1", "port": 443}, "streamSettings": object{"security": "reality", "realitySettings": object{"serverName": "example.org"}}})
		}
		data, _ := json.Marshal(object{"outbounds": out})
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	makeConfig("first")
	a := Config{Method: "xray", Source: "standalone", Outbound: "a", Host: "1.1.1.1", Port: 443, SNI: "example.org", Kind: "vless"}
	b := a
	b.Outbound = "b"
	var mu sync.Mutex
	cfg := []Config{b, a}
	limit := 1
	snapshot := func() ([]Config, int) { mu.Lock(); defer mu.Unlock(); return append([]Config(nil), cfg...), limit }
	x := NewXrayPool(ctx, snapshot, nil)
	defer func() { cancel(); x.Wait() }()
	x.sources = func() []XraySource { return []XraySource{{ID: "standalone", binary: "test", config: file}} }
	var starts, live atomic.Int32
	stopped := make(chan struct{}, 5)
	x.start = func(_ context.Context, _ string, dir string, data []byte, count int) *xrayChild {
		if live.Add(1) != 1 {
			t.Error("two children alive")
		}
		starts.Add(1)
		var parsed struct {
			Inbounds, Outbounds []object
			Routing             struct {
				Rules []struct {
					InboundTag  []string
					OutboundTag string
				}
			}
		}
		if json.Unmarshal(data, &parsed) != nil || len(parsed.Routing.Rules) != count || len(parsed.Outbounds) != count+1 || len(parsed.Inbounds) != count {
			t.Error("invalid routing")
			return nil
		}
		for i, rule := range parsed.Routing.Rules {
			if len(rule.InboundTag) != 1 || rule.InboundTag[0] != parsed.Inbounds[i]["tag"] || rule.OutboundTag != parsed.Outbounds[i+1]["tag"] || parsed.Inbounds[i]["listen"] != socketPath(dir, i) {
				t.Error("crossed routes")
			}
		}
		done := make(chan struct{})
		return &xrayChild{done: done, cancel: func() { live.Add(-1); close(done); stopped <- struct{}{} }}
	}
	entered := make(chan string, 4)
	release := make(chan struct{}, 4)
	x.probe = func(ctx context.Context, s string, _ <-chan struct{}, r *Result) {
		entered <- filepath.Base(s)
		select {
		case <-ctx.Done():
		case <-release:
			r.State = "up"
		}
	}
	check := func(c Config) { go x.Check(ctx, c) }
	next := func() string {
		select {
		case v := <-entered:
			return v
		case <-ctx.Done():
			t.Fatal("no probe")
			return ""
		}
	}
	check(a)
	if next() != "0.sock" {
		t.Fatal("first route")
	}
	check(b)
	select {
	case <-entered:
		t.Fatal("limit not enforced")
	case <-time.After(60 * time.Millisecond):
	}
	release <- struct{}{}
	if next() != "1.sock" {
		t.Fatal("second route")
	}
	release <- struct{}{}
	mu.Lock()
	limit = 2
	mu.Unlock()
	x.Changed()
	check(a)
	check(b)
	next()
	next()
	if starts.Load() != 1 {
		t.Fatal("unnecessary restart")
	}
	makeConfig("changed-credentials")
	x.Changed()
	release <- struct{}{}
	release <- struct{}{}
	check(a)
	next()
	if starts.Load() != 2 {
		t.Fatal("missing reload")
	}
	manual := a
	manual.Outbound = "c"
	manual.Paused = true
	mu.Lock()
	cfg = append(cfg, manual)
	mu.Unlock()
	check(manual)
	select {
	case <-entered:
		t.Fatal("replaced a busy child")
	case <-time.After(60 * time.Millisecond):
	}
	release <- struct{}{}
	if next() != "2.sock" || starts.Load() != 3 {
		t.Fatal("manual route missing")
	}
	release <- struct{}{}
	mu.Lock()
	cfg = nil
	mu.Unlock()
	x.Changed()
	for range 3 {
		select {
		case <-stopped:
		case <-ctx.Done():
			t.Fatal("child did not stop")
		}
	}
	if live.Load() != 0 {
		t.Fatal("child leaked")
	}
}
