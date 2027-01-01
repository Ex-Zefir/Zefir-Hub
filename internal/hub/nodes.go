package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"zefir/internal/agent"
	"zefir/internal/bot"
	"zefir/internal/hub/rebootcard"
)

func (h *Hub) create(name string) (*machine, string, error) {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return nil, "", bad
	}
	if len(h.d.Machines) >= 20 {
		return nil, "", errors.New("уже добавлено 20 VPS")
	}
	for _, m := range h.d.Machines {
		if strings.EqualFold(name, m.Name) {
			return nil, "", errors.New("это имя VPS уже используется")
		}
	}
	code := token()
	m := &machine{Node: Node{Name: name, ID: token()[:12], Day: 1, Created: now()}, Expires: now() + 900, Code: hash(code)}
	h.d.Machines[m.ID] = m
	return m, code, nil
}
func (h *Hub) enroll(r agent.EnrollRequest) (agent.EnrollResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.Demo && r.Code != "" && r.BootID != "" {
		for _, n := range h.d.Machines {
			if n.Code != hash(r.Code) || n.Expires <= now() {
				continue
			}
			key := token()
			n.Token = hash(key)
			n.Code = ""
			n.Expires = 0
			n.Created = now()
			n.Report = agent.Report{ID: n.ID, BootID: r.BootID, Hostname: r.Hostname, Arch: r.Arch, Version: r.Version, AllowReboot: r.AllowReboot}
			h.audit("Агент подключён · " + n.Name)
			h.persist()
			return agent.EnrollResponse{ID: n.ID, Token: key, Interval: h.d.Settings.Interval}, nil
		}
	}
	return agent.EnrollResponse{}, denied
}
func ram(r agent.Report) float64 {
	if r.MemTotal == 0 || r.MemAvail > r.MemTotal {
		return 0
	}
	return 100 * float64(r.MemTotal-r.MemAvail) / float64(r.MemTotal)
}
func cycle(stamp int64, day int) string {
	t := time.Unix(stamp, 0).UTC()
	if t.Day() < day {
		t = t.AddDate(0, -1, 0)
	}
	return t.Format("2006-01")
}
func delta(a, b uint64) uint64 {
	if a >= b {
		return a - b
	}
	return a
}
func (n *machine) watchedServices() map[string]bool {
	watched := make(map[string]bool, len(n.Units)+len(n.Containers))
	for _, name := range n.Units {
		watched["systemd:"+name] = true
	}
	for _, name := range n.Containers {
		watched["docker:"+name] = true
	}
	return watched
}

// An agent can briefly report the previous selection after a settings change.
// Only the latest set of monitored services counts toward recovery.
func (n *machine) servicesReady(services []agent.Service) bool {
	missing := n.watchedServices()
	for _, v := range services {
		key := v.Kind + ":" + v.Name
		if !missing[key] {
			continue
		}
		if v.State != "running" {
			return false
		}
		delete(missing, key)
	}
	return len(missing) == 0
}

func (h *Hub) record(n *machine, r agent.Report, t int64) bool {
	q := h.d.Settings
	prefix := "n:" + n.ID + ":"
	month := cycle(t, n.Day)
	if n.Month != month {
		n.Used = 0
		n.Month = month
	}
	if n.Last > 0 {
		if n.Report.BootID != r.BootID {
			n.Used += r.RX + r.TX
		} else {
			n.Used += delta(r.RX, n.Report.RX) + delta(r.TX, n.Report.TX)
		}
	}
	if t-n.Last >= 3*int64(q.Interval) {
		n.CPUStart = 0
		n.RAMStart = 0
	}
	n.Last = t
	n.Report = r
	h.alert(prefix+"offline", n.Name+" · агент вне связи", false)
	watch := func(key, desc string, on bool, start *int64) {
		if on {
			if *start == 0 {
				*start = t
			}
			if t-*start < 300 {
				return
			}
		} else {
			*start = 0
		}
		h.alert(prefix+key, n.Name+" · "+desc, on)
	}
	watch("cpu", "CPU выше 90%", r.CPU > 90, &n.CPUStart)
	if r.MemTotal > 0 {
		watch("ram", "доступно меньше 10% памяти", ram(r) > 90, &n.RAMStart)
	}
	for _, d := range r.Disks {
		if d.Total > 0 {
			h.alert(prefix+"disk:"+d.Mount, n.Name+" · меньше 15% места · "+d.Mount, float64(d.Free)/float64(d.Total) < 0.15)
		}
	}
	watched := n.watchedServices()
	for _, v := range r.Services {
		if watched[v.Kind+":"+v.Name] && (v.State == "stopped" || v.State == "running") {
			h.alert(prefix+"unit:"+v.Kind+":"+v.Name, n.Name+" · остановлен "+v.Name, v.State == "stopped")
		}
	}
	if len(n.History) > 0 && t-n.History[len(n.History)-1].At < int64(q.Detail) {
		return false
	}
	n.History = append(n.History, Point{t, r.CPU, ram(r), r.RXRate, r.TXRate})
	if len(n.History) > 120 {
		n.History = n.History[len(n.History)-120:]
	}
	return true
}
func (h *Hub) report(r agent.Report, key string, poll bool) (agent.Directive, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out agent.Directive
	n := h.d.Machines[r.ID]
	if h.Demo || n == nil || key == "" || n.Token != hash(key) || r.BootID == "" || len(r.BootID) > 128 || len(r.Services) > 128 || len(r.Disks) > 256 {
		return out, denied
	}
	t := now()
	if r.JobResult == "accepted" {
		j := n.Job
		if j == nil || j.Boot != r.BootID || j.ID != r.JobID || j.Phase != "sent" || t >= j.Accepted+45 || !h.canRun(j) {
			return out, denied
		}
	}
	out.Interval = h.d.Settings.Interval
	out.Units = n.Units
	out.Containers = n.Containers
	var dirty []string
	if !poll && h.record(n, r, t) {
		dirty = append(dirty, r.ID)
	}
	if busyAgent(n) {
		h.agentDirective(n, r, poll, &out, t)
	}
	if h.serviceReply(n, r, &out, poll, t) {
		h.persist(dirty...)
		return out, nil
	}
	if j := n.Job; j != nil {
		switch {
		case j.Boot != r.BootID:
			if !poll && h.bootVerified(n, j) {
				if n.servicesReady(r.Services) {
					h.progress(n, bootOK, true)
				} else if j.Phase != "boot" {
					j.Phase = "boot"
					h.progress(n, "ОС запущена. Ожидаю восстановления служб.", false)
				}
			}
		case r.JobID == j.ID && r.JobResult == "failed":
			h.progress(n, "Агент сообщил об ошибке перезагрузки.", true)
		case j.Sent == 0:
			if t >= j.Accepted+45 || !h.canRun(j) || !n.Report.AllowReboot {
				h.progress(n, "Срок команды истёк или доступ отозван.", true)
				break
			}
			j.Sent = t
			j.Phase = "sent"
			out.Reboot = &agent.Reboot{ID: j.ID, BootID: j.Boot, Expires: j.Accepted + 45}
			h.progress(n, "Команда передана агенту. Ожидаю новый запуск ОС.", false)
		case j.Phase == "sent" && r.JobID == j.ID && r.JobResult == "accepted":
			j.Phase = "accepted"
			n.Cool = t + 300
			h.progress(n, "Агент принял команду. Ожидаю возврат VPS.", false)
		}
	} else if poll {
		return out, nil
	}
	h.persist(dirty...)
	return out, nil
}
func (h *Hub) canRun(j *job) bool {
	return h.role(j.User) && (j.Chat >= 0 || j.Chat == h.d.Settings.Group)
}

// Called under the dispatch lock, immediately after a permission change.
// Regranting access must not revive an earlier ticket or an unacknowledged
// directive. Once accepted by the agent, only recovery tracking remains.
func (h *Hub) revokePending() {
	for key, j := range h.tickets {
		if !h.canRun(&j) {
			delete(h.tickets, key)
		}
	}
	for _, n := range h.d.Machines {
		j := n.Job
		if j != nil && (j.Sent == 0 || j.Phase == "sent") && !h.canRun(j) {
			h.progress(n, "Команда отменена. Доступ отозван или изменена разрешённая группа.", true)
		}
	}
}
func (h *Hub) reboot(action string, u, chat, msg int64, n *machine, ticket string) (json.RawMessage, error) {
	t := now()
	if action != "reboot" {
		j, ok := h.tickets[ticket]
		if !ok || j.User != u || j.Chat != chat || j.Message != msg || j.Requested+60 <= t {
			return nil, errors.New("подтверждение недействительно или истекло")
		}
		delete(h.tickets, ticket)
		if action == "cancel" {
			return bytesOf(M{"status": "Отменено"}), nil
		}
		if j.Plan != nil {
			return h.confirmBatch(j, t)
		}
		n = h.d.Machines[j.NodeID]
		if n == nil || j.Boot != n.Report.BootID {
			return nil, errors.New("состояние VPS изменилось")
		}
	}
	if n == nil || n.Last == 0 || t-n.Last >= 3*int64(h.d.Settings.Interval) {
		return nil, errors.New("агент не на связи")
	}
	if !n.Report.AllowReboot {
		return nil, errors.New("агент установлен без права перезагрузки")
	}
	if busyAgent(n) {
		return nil, errors.New("идёт обновление агента")
	}
	if n.Job != nil || h.inPlan(n.ID) {
		return nil, errors.New("перезагрузка уже запрошена")
	}
	if n.Cool > t {
		return nil, bot.RebootPause(n.Cool - t)
	}
	if action == "reboot" {
		k := token()[:20]
		h.tickets[k] = job{ID: k, User: u, Chat: chat, Message: msg, Boot: n.Report.BootID, NodeID: n.ID, Requested: t}
		return bytesOf(M{"ticket": k, "expires": t + 60}), nil
	}
	n.Cool = t + 300
	n.Job = &job{ID: ticket, User: u, Chat: chat, Message: msg, Boot: n.Report.BootID, NodeID: n.ID, Accepted: t}
	h.progress(n, "Перезагрузка подтверждена. Ожидаю агента.", false)
	h.persist()
	return bytesOf(M{"status": "Команда подтверждена. Ожидаю агента."}), nil
}

type updateMsg struct {
	chat, id  int64
	text      string
	transient bool
	card      *rebootcard.Card
}

func (h *Hub) progress(m *machine, phase string, done bool) {
	j := m.Job
	if h.batchProgress(m, j, phase, done) {
		return
	}
	text := fmt.Sprintf("%s · инициатор %d\n%s", m.Name, j.User, phase)
	h.audit(text)
	if (done || j.Sent == 0) && j.Chat != 0 && j.Message != 0 && h.Telegram != "" {
		if !done {
			phase = ""
		}
		select {
		case h.edits <- singleRebootUpdate(m, now(), phase):
		default:
		}
	}
	if done {
		m.Job = nil
	}
}
func (h *Hub) tick(t int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, a := range h.links {
		if a.Expires <= t {
			delete(h.links, k)
		}
	}
	for k, a := range h.sessions {
		if a.Expires <= t {
			delete(h.sessions, k)
		}
	}
	for k, a := range h.tickets {
		if a.Requested+60 <= t {
			delete(h.tickets, k)
		}
	}
	changed := false
	for id, n := range h.d.Machines {
		if busyAgent(n) && t >= n.Upgrade.Expires {
			h.upgradeStatus(n, "failed", "Нет подтверждения запуска. Проверьте версию и связь с агентом.")
			changed = true
		}
		if h.Demo && n.Token == "demo" {
			n.Last = t
		}
		if n.Code != "" && n.Expires <= t {
			h.forget(id)
			delete(h.d.Machines, id)
			changed = true
			continue
		}
		if n.Token != "" && t-max(n.Last, n.Created) >= 3*int64(h.d.Settings.Interval) {
			k := "n:" + id + ":offline"
			if _, ok := h.d.Alerts[k]; !ok {
				h.alert(k, n.Name+" · агент вне связи", true)
				changed = true
			}
		}
		if j := n.Job; j != nil {
			if j.Sent == 0 && t >= j.Accepted+45 {
				h.progress(n, "Агент не получил команду вовремя. Запрос отменён.", true)
				changed = true
			} else if t >= j.Accepted+600 {
				h.progress(n, "Восстановление не подтверждено за 10 минут. Проверьте VPS.", true)
				changed = true
			}
		}
	}
	if h.advance(t) {
		changed = true
	}
	if changed {
		h.persist()
	}
	if h.Demo {
		return
	}
	for _, s := range h.services {
		if len(h.running) >= 4 {
			break
		}
		if !s.Paused && !h.running[s.ID] && t >= s.Last+int64(s.Interval)*60 {
			h.launch(s)
		}
	}
	if h.lastCleanup+3600 < t {
		h.cleanup(t)
		h.lastCleanup = t
	}
	if h.Repo != "" && !h.updating && t >= h.d.Release.Checked+86400 {
		h.d.Release.Checked = t
		go func() { _, _ = h.dispatch(h.ctx, h.Owner, 0, 0, "versions", nil) }()
	}
}
