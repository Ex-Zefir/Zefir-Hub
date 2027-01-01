package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"zefir/internal/checks"
)

var denied = errors.New("нет доступа")
var bad = errors.New("проверьте параметры")
var missing = errors.New("объект не найден")
var objectName = regexp.MustCompile(`^[[:alnum:]][[:alnum:]@._:-]{0,119}$`)
var containerName = regexp.MustCompile(`^[[:alnum:]][[:alnum:]_.-]{0,127}$`)

func validName(s string) bool {
	return len(strings.TrimSpace(s)) > 0 && len(s) <= 120 && !strings.ContainsAny(s, "\r\n\x00<>")
}
func (h *Hub) dispatch(ctx context.Context, u, chat, msg int64, action string, data json.RawMessage) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.role(u) || chat > 0 && chat != u {
		return nil, denied
	}
	group := chat < 0
	if group && (chat != h.d.Settings.Group || !slices.Contains([]string{"state", "batch", "reboot", "confirm", "cancel"}, action)) {
		return nil, denied
	}
	owner := u == h.Owner
	if !owner && slices.Contains([]string{"admin", "update", "rollback", "install", "fingerprint", "updateAgent"}, action) {
		return nil, denied
	}
	if h.Demo && slices.Contains([]string{"check", "update", "rollback", "versions", "install", "fingerprint", "test"}, action) {
		return nil, errors.New("в демонстрации внешние подключения отключены")
	}
	if len(data) == 0 {
		data = []byte("{}")
	}
	var p struct {
		ID, Name, Ticket, Version, Text string
		User                            int64
		Remove                          bool
		Units, Containers               []string
		LimitGB                         float64
		Day                             int
		Items                           []checks.Config
		Hours                           int
	}
	if e := json.Unmarshal(data, &p); e != nil {
		return nil, bad
	}
	m := h.d.Machines[p.ID]
	s := h.services[p.ID]
	var result any = M{}
	var dirty []string
	switch action {
	case "collection", "order", "bind":
		if !owner {
			return nil, denied
		}
		if err := h.organize(action, data); err != nil {
			return nil, err
		}
	case "batch":
		return h.prepareBatch(u, chat, msg, data)
	case "state":
		if group {
			var list []M
			for _, n := range h.d.Machines {
				if n.Token != "" {
					list = append(list, M{"id": n.ID, "name": n.Name})
				}
			}
			slices.SortFunc(list, func(a, b M) int {
				if earlier(h.d.Orders["nodes"], a["id"].(string), b["id"].(string), a["name"].(string), b["name"].(string)) {
					return -1
				}
				return 1
			})
			groups := []M{}
			for _, g := range h.d.Groups {
				if len(g.Nodes) > 0 {
					groups = append(groups, M{"ID": g.ID, "Name": g.Name, "Nodes": g.Nodes})
				}
			}
			return bytesOf(M{"nodes": list, "groups": groups}), nil
		}
		return h.snapshot(u), nil
	case "history":
		if m != nil {
			from := now() - int64(min(max(1, p.Hours), 24*h.d.Settings.Days))*3600
			return bytesOf(M{"points": h.points(p.ID, from)}), nil
		}
		if s != nil {
			hours := h.d.Settings.Days * 24
			if p.Hours > 0 {
				hours = min(hours, p.Hours)
			}
			points, err := h.servicePoints(s, now()-int64(hours)*3600)
			if err != nil {
				return nil, err
			}
			return bytesOf(M{"points": points}), nil
		}
		return nil, missing
	case "login":
		if chat != u {
			return nil, denied
		}
		return bytesOf(M{"url": h.login(u)}), nil
	case "admin":
		if p.User <= 0 || p.User > 1<<52 || p.User == h.Owner {
			return nil, bad
		}
		if p.Remove {
			h.d.Admins = slices.DeleteFunc(h.d.Admins, func(v int64) bool { return v == p.User })
			for key, a := range h.sessions {
				if a.User == p.User {
					delete(h.sessions, key)
				}
			}
			for key, a := range h.links {
				if a.User == p.User {
					delete(h.links, key)
				}
			}
			h.revokePending()
			delete(h.d.Contacts, p.User)
			h.audit(fmt.Sprintf("Снят администратор %d", p.User))
		} else if !h.role(p.User) {
			h.d.Admins = append(h.d.Admins, p.User)
			h.audit(fmt.Sprintf("Назначен администратор %d", p.User))
		}
	case "test":
		if p.User == 0 {
			p.User = u
		}
		if !h.role(p.User) || !owner && p.User != u {
			return nil, denied
		}
		h.mu.Unlock()
		err := h.tg.Notify(ctx, p.User, "Zefir Hub · Тест уведомлений. Личные сообщения работают.")
		h.mu.Lock()
		h.contact(p.User, err)
		if err != nil {
			h.persist()
			return nil, err
		}
	case "settings":
		a := h.d.Settings
		if json.Unmarshal(data, &a) != nil || a.Interval < 5 || a.Interval > 3600 || a.Detail < 5 || a.Detail > 86400 || a.Days < 1 || a.Days > 365 || a.XrayParallel < 1 || a.XrayParallel > 4 || a.Budget < 0 || a.Budget > 100000 || a.Group > 0 || a.Group < -(1<<52) {
			return nil, bad
		}
		old := h.d.Settings
		if !owner && (old.XrayParallel != a.XrayParallel || old.Group != a.Group || old.AllowPaid != a.AllowPaid || old.Budget != a.Budget) {
			return nil, denied
		}
		h.d.Settings = a
		if a.Group != old.Group {
			h.revokePending()
		}
		h.audit(fmt.Sprintf("Настройки изменены · %d", u))
	case "xuiSettings", "xuiTest", "xuiSave", "xuiReset":
		if !owner || chat != 0 || h.Demo {
			return nil, denied
		}
		return h.manageXUI(ctx, action, data)
	case "xraySources":
		if !owner || chat != 0 || h.Demo {
			return nil, denied
		}
		sources := h.xraySources()
		h.mu.Unlock()
		for i := range sources {
			sources[i].Inspect(ctx)
		}
		h.mu.Lock()
		return bytesOf(sources), nil
	case "saveService", "addMany":
		if s != nil && s.Method == "xray" && !owner {
			return nil, denied
		}
		list := h.list()
		if action == "saveService" {
			var a checks.Config
			if json.Unmarshal(data, &a) != nil {
				return nil, bad
			}
			p.Items = []checks.Config{a}
			if p.ID != "" && s == nil {
				return nil, missing
			}
		} else if p.ID != "" {
			return nil, bad
		}
		if len(p.Items) == 0 || len(list)+len(p.Items) > 50 && s == nil {
			return nil, errors.New("выберите от 1 до 50 сервисов с учётом уже добавленных")
		}
		list = slices.DeleteFunc(list, func(v checks.Service) bool { return v.ID == p.ID })
		for i := range p.Items {
			c := &p.Items[i]
			c.Method = strings.ToLower(strings.TrimSpace(c.Method))
			if c.Method == "xray" {
				if !owner || action != "saveService" || h.Demo {
					return nil, denied
				}
				if s == nil || s.Method != "xray" || c.Source != s.Source || c.Outbound != s.Outbound || c.Host != s.Host || c.Port != s.Port || c.SNI != s.SNI || c.Kind != s.Kind {
					if chat != 0 {
						return nil, denied
					}
					var before checks.Config
					if s != nil {
						before = s.Config
					}
					sources, revision := h.xraySources(), h.xuiRevision
					h.mu.Unlock()
					err := checks.BindXray(ctx, c, sources)
					h.mu.Lock()
					if c.Source == "3x-ui" && revision != h.xuiRevision {
						return nil, errors.New("Подключение 3x-ui изменилось. Обновите список")
					}
					if h.services[p.ID] != s || s != nil && !reflect.DeepEqual(before, s.Config) {
						return nil, errors.New("карточка изменилась, откройте заново")
					}
					list = h.list()
					if s == nil && len(list) >= 50 {
						return nil, bad
					}
					list = slices.DeleteFunc(list, func(v checks.Service) bool { return v.ID == p.ID })
					if err != nil {
						return nil, err
					}
				}
			}
			if e := c.Validate(); e != nil {
				return nil, e
			}
			if checks.Duplicate(*c, list) {
				return nil, errors.New("такой сервис уже добавлен")
			}
			list = append(list, checks.Service{Config: *c})
		}
		for _, c := range p.Items {
			target := s
			if target == nil {
				target = &checks.Service{ID: token()[:12]}
				h.services[target.ID] = target
			}
			a, b := target.Config, c
			a.Name = b.Name
			a.Public = b.Public
			a.Interval = b.Interval
			a.Paused = b.Paused
			if !reflect.DeepEqual(a, b) {
				h.clearAlerts("s:" + target.ID + ":")
				*target = checks.Service{ID: target.ID}
			}
			target.Config = c
			dirty = append(dirty, target.ID)
		}
		result = M{"added": len(dirty), "id": dirty[0]}
		h.audit(fmt.Sprintf("Сохранено сервисов · %d · %d", len(dirty), u))
	case "deleteService":
		if s != nil && s.Method == "xray" && !owner {
			return nil, denied
		}
		if h.inPlan(p.ID) {
			return nil, bad
		}
		if s == nil {
			return nil, missing
		}
		h.clearAlerts("s:" + p.ID + ":")
		h.forget(p.ID)
		delete(h.services, p.ID)
		dirty = []string{p.ID}
		h.audit(fmt.Sprintf("Удалён сервис %s · %d", s.Name, u))
	case "check":
		if s == nil {
			return nil, missing
		}
		if h.running[s.ID] {
			return nil, errors.New("проверка уже запущена")
		}
		h.launch(s)
		return bytesOf(result), nil
	case "import":
		list := h.list()
		if h.Demo {
			v, e := checks.ImportText(p.Text, list)
			return bytesOf(v), e
		}
		h.mu.Unlock()
		v, e := checks.Import(ctx, p.Text, list)
		h.mu.Lock()
		if e != nil {
			return nil, e
		}
		if !h.role(u) {
			return nil, denied
		}
		return bytesOf(v), nil
	case "newNode":
		n, code, e := h.create(p.Name)
		if e != nil {
			return nil, e
		}
		result = M{"id": n.ID, "code": code, "command": h.installCommand(code), "expires": n.Expires}
		h.audit(fmt.Sprintf("Выдан код подключения для %s · %d", n.Name, u))
	case "node":
		if h.inPlan(p.ID) {
			return nil, bad
		}
		if m == nil {
			return nil, missing
		}
		if !validName(p.Name) || p.Day < 1 || p.Day > 28 || p.LimitGB < 0 || p.LimitGB > 1e9 || len(p.Units)+len(p.Containers) > 64 {
			return nil, bad
		}
		for _, v := range p.Units {
			if !objectName.MatchString(v) {
				return nil, bad
			}
		}
		for _, v := range p.Containers {
			if !containerName.MatchString(v) {
				return nil, bad
			}
		}
		for _, n := range h.d.Machines {
			if n.ID != m.ID && strings.EqualFold(n.Name, strings.TrimSpace(p.Name)) {
				return nil, errors.New("имя уже занято")
			}
		}
		m.Name = strings.TrimSpace(p.Name)
		m.Units = p.Units
		m.Containers = p.Containers
		watched := m.watchedServices()
		for key := range h.d.Alerts {
			if service, ok := strings.CutPrefix(key, "n:"+m.ID+":unit:"); ok && !watched[service] {
				delete(h.d.Alerts, key)
			}
		}
		m.LimitGB = p.LimitGB
		m.Day = p.Day
		h.audit(fmt.Sprintf("Настроен VPS %s · %d", m.Name, u))
	case "deleteNode":
		if m == nil {
			return nil, missing
		}
		if busyAgent(m) {
			return nil, errors.New("идёт обновление агента")
		}
		if m.Job != nil || h.inPlan(p.ID) {
			return nil, errors.New("идёт перезагрузка")
		}
		h.clearAlerts("n:" + p.ID + ":")
		h.forget(p.ID)
		delete(h.d.Machines, p.ID)
		dirty = []string{p.ID}
		h.audit(fmt.Sprintf("Отключён VPS %s · %d", m.Name, u))
	case "reboot", "confirm", "cancel":
		pending := h.tickets[p.Ticket]
		result, err := h.reboot(action, u, chat, msg, m, p.Ticket)
		if err == nil && action == "confirm" && u != h.Owner && h.Telegram != "" {
			if b := pending.Plan; b != nil {
				if b.Op == "reboot" && !b.Done {
					h.tg.NotifyReboot(h.ctx, ctx, h.Owner, u, chat, fmt.Sprintf("📁 %s · %d VPS", b.Name, len(b.Steps)), b.Started)
				}
			} else if n := h.d.Machines[pending.NodeID]; n != nil && n.Job != nil {
				h.tg.NotifyReboot(h.ctx, ctx, h.Owner, u, chat, "🖥 "+n.Name, n.Job.Accepted)
			}
		}
		return result, err
	case "updateAgent":
		return h.startUpgrade(m, p.Version, chat, data)
	case "fingerprint", "install":
		if chat != 0 {
			return nil, denied
		}
		var r sshInput
		if json.Unmarshal(data, &r) != nil {
			return nil, bad
		}
		return h.ssh(ctx, r, action == "install")
	case "versions", "update", "rollback":
		if action != "versions" && h.activeBatch() {
			return nil, bad
		}
		return h.versions(ctx, action, p.Version)
	default:
		return nil, bad
	}
	if len(dirty) > 0 || action == "settings" {
		h.xray.Changed()
	}
	h.persist(dirty...)
	return bytesOf(result), nil
}
func (h *Hub) login(u int64) string {
	t := token()
	h.links[hash(t)] = session{User: u, Expires: now() + 60}
	return h.URL + "/#login=" + t
}
func (h *Hub) contact(u int64, err error) {
	if h.role(u) {
		v := "доставлено"
		if err != nil {
			v = "нет связи"
		}
		h.d.Contacts[u] = v
	}
}
func (h *Hub) clearAlerts(prefix string) {
	for k := range h.d.Alerts {
		if strings.HasPrefix(k, prefix) {
			delete(h.d.Alerts, k)
		}
	}
}
func (h *Hub) alert(id, text string, on bool) {
	_, found := h.d.Alerts[id]
	if found == on {
		return
	}
	if on {
		h.d.Alerts[id] = event{id, now(), text}
		text = "🔴 " + text
	} else {
		delete(h.d.Alerts, id)
		text = "🟢 Восстановлено · " + text
	}
	h.audit(text)
	if h.Telegram == "" {
		return
	}
	ids := append(slices.Clone(h.d.Admins), h.Owner)
	go func() {
		for _, u := range ids {
			h.mu.Lock()
			ok := h.role(u)
			h.mu.Unlock()
			if !ok {
				continue
			}
			e := h.tg.Notify(h.ctx, u, text)
			h.mu.Lock()
			h.contact(u, e)
			h.mu.Unlock()
		}
	}()
}
func (h *Hub) xraySnapshot() ([]checks.Config, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var cfg []checks.Config
	for id, s := range h.services {
		if s.Method == "xray" && (!s.Paused || h.running[id]) {
			cfg = append(cfg, s.Config)
		}
	}
	return cfg, h.d.Settings.XrayParallel
}
func (h *Hub) launch(s *checks.Service) {
	h.running[s.ID] = true
	id, c, a := s.ID, s.Config, h.d.Settings
	go func() {
		ctx, cancel := context.WithTimeout(h.ctx, 3*time.Minute)
		defer cancel()
		var r []checks.Result
		if c.Method == "xray" {
			r = h.xray.Check(ctx, c)
		} else {
			r = h.gp.Check(ctx, c, a.Budget, a.AllowPaid)
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.running, id)
		if c.Method == "xray" && (c.Paused || h.services[id] == nil || h.services[id].Paused) {
			h.xray.Changed()
		}
		if s := h.services[id]; s != nil && reflect.DeepEqual(s.Config, c) {
			for _, e := range s.Apply(r, h.d.Settings.Days) {
				h.alert("s:"+id+":"+e.Region, c.Name+" · сеть · "+e.Region, e.Open)
			}
			h.persist(id)
		} else {
			h.persist()
		}
	}()
}
