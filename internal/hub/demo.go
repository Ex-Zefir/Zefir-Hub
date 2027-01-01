package hub

import (
	"fmt"
	"math"
	"zefir/internal/agent"
	"zefir/internal/checks"
)

func (h *Hub) seed() {
	t := now()
	for i, name := range []string{"Москва · Telegram", "Франкфурт · Vision", "Амстердам · WEB", "Хельсинки · gRPC", "Варшава · XHTTP", "Стокгольм · Telegram"} {
		id := fmt.Sprintf("srv%d", i)
		kind := []string{"mt-ee", "vless-vision", "web", "grpc", "xhttp", "mt-dd"}[i]
		method := "tcp"
		if i == 2 {
			method = "https"
		}
		s := &checks.Service{ID: id, Config: checks.Config{Name: name, Kind: kind, Method: method, Port: 443, Host: fmt.Sprintf("demo%d.example.org", i), Public: true, Probes: 3, Interval: 20, Regions: []string{"RU"}}}
		for j := 89; j >= 0; j-- {
			r := checks.Result{At: t - int64(j*1200+i*54+12), Region: "RU", Total: 3, OK: 3, State: "up", Ms: float64(26+i*7) + math.Round(6*math.Sin(float64(j+i)))}
			if i == 0 && j < 3 || j == 20+i*4 || j == 21+i*4 {
				r.OK = 0
				r.Failed = 3
				r.State = "down"
				r.Ms = 0
			}
			if j == 45+i {
				r.OK = 2
				r.Failed = 1
				r.State = "partial"
			}
			s.Apply([]checks.Result{r}, 30)
		}
		h.services[id] = s
	}
	h.d.Alerts["s:srv0:RU"] = event{"s:srv0:RU", t - 1212, "Москва · Telegram · сеть · RU"}
	for i, name := range []string{"Берлин", "Амстердам", "Хельсинки", "Стокгольм"} {
		id := fmt.Sprintf("node%d", i)
		n := &machine{Node: Node{Name: name, ID: id, Day: 1, LimitGB: 1000, Units: []string{"nginx.service"}, Used: uint64(90+i*31) << 30, Created: t - 72000}, Token: "demo"}
		h.d.Machines[id] = n
		for j := 90; j >= 0; j-- {
			k := float64(j + i*7)
			r := agent.Report{ID: id, BootID: "demo", CPU: float64(i*9+21) + 10*math.Cos(k/4) + 6*math.Sin(k), Load1: 0.6, MemTotal: 4 << 30, MemAvail: uint64(2600-i*300) << 20, Arch: "amd64", Uptime: 1254301, Version: h.Version, RXRate: 1.75e6 + 4e5*math.Sin(k), TXRate: 6.32e6, Connections: 134, AllowReboot: true, Disks: []agent.Disk{{Mount: "/", Total: 60 << 30, Free: 39 << 30}}, Services: []agent.Service{{Name: "nginx.service", State: "running", Kind: "systemd", Memory: 125 << 20, CPU: 0.5}}}
			h.record(n, r, t-int64(j*60+i*2))
		}
		n.Report.CanUpdate = i != 0
		if i == 0 {
			n.Report.Version = "v0.1.0"
		}
		if i == 1 {
			n.Report.Version = "v0.1.9"
		}
	}
	h.audit("Открыт демонстрационный стенд")
}
