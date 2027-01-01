package checks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A single goroutine owns the child. Configuration changes drain active
// requests before swapping sockets, so a probe never switches routes mid-flight.
type XrayPool struct {
	jobs     chan xrayJob
	changed  chan struct{}
	stopped  chan struct{}
	snapshot func() ([]Config, int)
	sources  func() []XraySource
	start    func(context.Context, string, string, []byte, int) *xrayChild
	probe    func(context.Context, string, <-chan struct{}, *Result)
}
type xrayJob struct {
	ctx   context.Context
	cfg   Config
	reply chan Result
}

func NewXrayPool(ctx context.Context, snapshot func() ([]Config, int), sources func() []XraySource) *XrayPool {
	x := &XrayPool{jobs: make(chan xrayJob, 50), changed: make(chan struct{}, 1), stopped: make(chan struct{}), snapshot: snapshot, sources: sources, start: startXray, probe: probeXray}
	go x.loop(ctx)
	return x
}
func (x *XrayPool) Wait() { <-x.stopped }
func (x *XrayPool) Changed() {
	if x == nil {
		return
	}
	select {
	case x.changed <- struct{}{}:
	default:
	}
}
func (x *XrayPool) Check(ctx context.Context, c Config) []Result {
	j := xrayJob{ctx, c, make(chan Result, 1)}
	if x != nil {
		select {
		case x.jobs <- j:
			select {
			case r := <-j.reply:
				return []Result{r}
			case <-ctx.Done():
			case <-x.stopped:
			}
		case <-ctx.Done():
		case <-x.stopped:
		}
	}
	return []Result{{Region: "Панель", State: "unknown", At: time.Now().Unix(), Note: "Проверка отменена"}}
}

type xrayChild struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func (p *xrayChild) stop() {
	if p != nil {
		p.cancel()
		<-p.done
	}
}
func (p *xrayChild) alive() bool {
	if p == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}
func startXray(parent context.Context, bin, dir string, data []byte, count int) *xrayChild {
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, bin, "run", "-c", "stdin:")
	cmd.Dir = dir
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(data)
	if cmd.Start() != nil {
		cancel()
		return nil
	}
	p := &xrayChild{cancel, make(chan struct{})}
	go func() { _ = cmd.Wait(); close(p.done) }()
	timer := time.NewTimer(8 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			p.stop()
			return nil
		case <-p.done:
			p.stop()
			return nil
		case <-timer.C:
			p.stop()
			return nil
		case <-tick.C:
			ready := true
			for i := range count {
				f, e := os.Stat(socketPath(dir, i))
				if e != nil || f.Mode()&os.ModeSocket == 0 {
					ready = false
					break
				}
			}
			if ready {
				return p
			}
		}
	}
}
func socketPath(dir string, i int) string { return filepath.Join(dir, strconv.Itoa(i)+".sock") }
func renderXray(dir string, profiles []profile) []byte {
	var in, rules []object
	out := []object{{"tag": "reject", "protocol": "blackhole"}}
	for i, p := range profiles {
		// The same tag may exist in both sources. Generate independent route IDs.
		tag := strconv.Itoa(i)
		in = append(in, object{"tag": "in" + tag, "listen": socketPath(dir, i), "protocol": "dokodemo-door", "settings": object{"address": probeHost, "port": 443, "network": "tcp"}})
		p.raw["tag"] = "out" + tag
		out = append(out, p.raw)
		rules = append(rules, object{"type": "field", "inboundTag": []string{"in" + tag}, "outboundTag": "out" + tag})
	}
	data, _ := json.Marshal(object{"log": object{"loglevel": "none"}, "inbounds": in, "outbounds": out, "routing": object{"rules": rules}})
	return data
}
func routeKey(c Config) string { return c.Source + "\x00" + c.Outbound }

type xrayRoute struct{ socket, note string }
type xrayRuntime struct {
	child      *xrayChild
	dir, stamp string
	hash       [32]byte
	routes     map[string]xrayRoute
	refresh    time.Time
}

func (r *xrayRuntime) close() {
	r.child.stop()
	if r.dir != "" {
		_ = os.RemoveAll(r.dir)
	}
	*r = xrayRuntime{}
}
func fileStamp(path string) string {
	f, e := os.Stat(path)
	if e != nil {
		return path + "?"
	}
	return fmt.Sprintf("%s:%d:%d:%d", path, f.Size(), f.ModTime().UnixNano(), f.Mode())
}

func (x *XrayPool) prepare(ctx context.Context, r *xrayRuntime, cfg []Config) {
	if len(cfg) == 0 {
		r.close()
		return
	}
	slices.SortFunc(cfg, func(a, b Config) int { return strings.Compare(routeKey(a), routeKey(b)) })
	sources := x.sources()
	var stamp strings.Builder
	for _, c := range cfg {
		fmt.Fprintf(&stamp, "%q:%q:%d:%q:%q;", routeKey(c), c.Host, c.Port, c.Kind, c.SNI)
	}
	for _, s := range sources {
		if s.config != "" {
			stamp.WriteString(fileStamp(s.config))
		}
		stamp.WriteString(fileStamp(s.binary))
		fmt.Fprintf(&stamp, "/%d/", s.revision)
	}
	if stamp.String() == r.stamp && time.Now().Before(r.refresh) && (r.child == nil || r.child.alive()) {
		return
	}
	r.stamp = stamp.String()
	r.refresh = time.Now().Add(time.Minute)
	r.routes = map[string]xrayRoute{}
	var profiles []profile
	var binary string
	for _, s := range sources {
		if !slices.ContainsFunc(cfg, func(c Config) bool { return s.ID == c.Source }) {
			continue
		}
		available := map[string]profile{}
		s.readProfiles(ctx, "", func(p profile) { available[p.cfg.Outbound] = p })
		for _, c := range cfg {
			if c.Source != s.ID {
				continue
			}
			k := routeKey(c)
			p, ok := available[c.Outbound]
			if !ok {
				note := s.Note
				if note == "" {
					note = "Исходящее недоступно, обновите список"
				}
				r.routes[k] = xrayRoute{note: note}
				continue
			}
			if p.cfg.Host != c.Host || p.cfg.Port != c.Port || p.cfg.Kind != c.Kind || p.cfg.SNI != c.SNI {
				r.routes[k] = xrayRoute{note: "Исходящее изменилось. Проверьте и сохраните сервис заново"}
				continue
			}
			if binary == "" {
				binary = s.binary
			}
			profiles = append(profiles, p)
		}
	}
	// Resolve each selected host once per refresh, with bounded parallelism.
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i := range profiles {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			p := &profiles[i]
			lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			ips, err := net.DefaultResolver.LookupNetIP(lookup, "ip", p.cfg.Host)
			if err != nil || len(ips) == 0 {
				p.raw = nil
				return
			}
			for _, ip := range ips {
				if !publicIP(ip) {
					p.raw = nil
					return
				}
			}
			slices.SortFunc(ips, func(a, b netip.Addr) int { return a.Compare(b) })
			p.server["address"] = ips[0].Unmap().String()
		})
	}
	wg.Wait()
	profiles = slices.DeleteFunc(profiles, func(p profile) bool {
		if p.raw != nil {
			return false
		}
		r.routes[routeKey(p.cfg)] = xrayRoute{note: "Не удалось определить публичный IP узла"}
		return true
	})
	if len(profiles) == 0 {
		r.child.stop()
		r.child = nil
		return
	}
	if r.dir == "" {
		dir, err := os.MkdirTemp("", "zefir-check-")
		if err != nil {
			return
		}
		r.dir = dir
	}
	data := renderXray(r.dir, profiles)
	hash := sha256.Sum256(append(data, fileStamp(binary)...))
	for i, p := range profiles {
		r.routes[routeKey(p.cfg)] = xrayRoute{socket: socketPath(r.dir, i)}
	}
	if r.child.alive() && hash == r.hash {
		return
	}
	r.child.stop()
	// A killed Xray can leave socket files behind.
	entries, _ := os.ReadDir(r.dir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sock") {
			_ = os.Remove(filepath.Join(r.dir, e.Name()))
		}
	}
	r.hash = hash
	r.child = x.start(ctx, binary, r.dir, data, len(profiles))
	if r.child == nil {
		return
	}

}

func (x *XrayPool) loop(ctx context.Context) {
	var r xrayRuntime
	defer close(x.stopped)
	defer r.close()
	finished := make(chan struct{}, 4)
	active := 0
	dirty := false
	limit := 1
	for {
		if active == 0 && dirty {
			cfg, n := x.snapshot()
			limit = min(4, max(1, n))
			if r.dir != "" {
				x.prepare(ctx, &r, cfg)
			}
			dirty = false
		}
		var jobs <-chan xrayJob
		if active > 0 && time.Now().After(r.refresh) {
			dirty = true
		}
		if active < limit && !dirty {
			jobs = x.jobs
		}
		select {
		case <-ctx.Done():
			return
		case <-x.changed:
			dirty = true
		case <-finished:
			active--
		case j := <-jobs:
			if j.ctx.Err() != nil {
				continue
			}
			// A manual check of a paused service may need a new socket.
			if _, ok := r.routes[routeKey(j.cfg)]; !ok && j.cfg.Paused {
				for active > 0 {
					select {
					case <-finished:
						active--
					case <-ctx.Done():
						return
					}
				}
			}
			if active == 0 {
				cfg, n := x.snapshot()
				limit = min(4, max(1, n))
				x.prepare(ctx, &r, cfg)
			}
			route := r.routes[routeKey(j.cfg)]
			result := Result{Region: "Панель", State: "unknown", Note: route.note, At: time.Now().Unix()}
			if route.socket == "" || !r.child.alive() {
				if result.Note == "" {
					result.Note = "Проверочный Xray-core недоступен. Проверьте настройки исходящих"
				}
				j.reply <- result
				continue
			}
			active++
			done := r.child.done
			go func() {
				x.probe(j.ctx, route.socket, done, &result)
				result.At = time.Now().Unix()
				j.reply <- result
				finished <- struct{}{}
			}()
		}
	}
}
