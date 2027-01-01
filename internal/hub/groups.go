package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"zefir/internal/agent"
)

type collection struct {
	ID, Name        string
	Nodes, Services []string
	Width           int
	Continue        bool
}
type binding struct{ Node, Target string }

func earlier(order []string, a, b, x, y string) bool {
	i, j := slices.Index(order, a), slices.Index(order, b)
	if i != j {
		return i >= 0 && (j < 0 || i < j)
	}
	return x < y || x == y && a < b
}
func (h *Hub) forget(id string) {
	for k, v := range h.d.Orders {
		h.d.Orders[k] = slices.DeleteFunc(v, func(s string) bool { return s == id })
	}
	for i := range h.d.Groups {
		g := &h.d.Groups[i]
		g.Nodes = slices.DeleteFunc(g.Nodes, func(s string) bool { return s == id })
		g.Services = slices.DeleteFunc(g.Services, func(s string) bool { return s == id })
	}
	for k, b := range h.d.Bindings {
		if k == id || b.Node == id {
			delete(h.d.Bindings, k)
		}
	}
}
func (h *Hub) organize(action string, data []byte) error {
	var p struct {
		collection
		binding
		Kind            string
		Order           []string
		Remove, Overlap bool
	}
	if json.Unmarshal(data, &p) != nil {
		return bad
	}
	if h.activeBatch() {
		return errors.New("дождитесь завершения операции")
	}
	ids := map[string]bool{}
	index := -1
	for i, g := range h.d.Groups {
		if g.ID == p.ID {
			index = i
		}
		ids[g.ID] = true
	}
	switch action {
	case "order":
		switch p.Kind {
		case "groups":
		case "nodes":
			ids = map[string]bool{}
			for k := range h.d.Machines {
				ids[k] = true
			}
		case "services":
			ids = map[string]bool{}
			for k := range h.services {
				ids[k] = true
			}
		default:
			return bad
		}
		if len(p.Order) != len(ids) {
			return bad
		}
		for _, k := range p.Order {
			if !ids[k] {
				return bad
			}
			delete(ids, k)
		}
		if p.Kind == "groups" {
			slices.SortFunc(h.d.Groups, func(a, b collection) int { return slices.Index(p.Order, a.ID) - slices.Index(p.Order, b.ID) })
		} else {
			if h.d.Orders == nil {
				h.d.Orders = map[string][]string{}
			}
			h.d.Orders[p.Kind] = p.Order
		}
	case "bind":
		if h.services[p.ID] == nil {
			return missing
		}
		if p.Remove {
			delete(h.d.Bindings, p.ID)
			return nil
		}
		n := h.d.Machines[p.Node]
		if n == nil || !n.watchedServices()[p.Target] {
			return bad
		}
		if h.d.Bindings == nil {
			h.d.Bindings = map[string]binding{}
		}
		h.d.Bindings[p.ID] = p.binding
	case "collection":
		if p.ID != "" && index < 0 {
			return missing
		}
		if p.Remove {
			if index < 0 {
				return bad
			}
			h.d.Groups = slices.Delete(h.d.Groups, index, index+1)
			h.forget(p.ID)
			return nil
		}
		p.Name = strings.TrimSpace(p.Name)
		if !validName(p.Name) || p.Width < 0 || p.Width > 100 {
			return bad
		}
		seen := map[string]bool{}
		for _, id := range p.Nodes {
			if seen[id] || h.d.Machines[id] == nil {
				return bad
			}
			seen[id] = true
		}
		for _, id := range p.Services {
			if seen[id] || h.services[id] == nil {
				return bad
			}
			seen[id] = true
		}
		for _, g := range h.d.Groups {
			if g.ID == p.ID {
				continue
			}
			if strings.EqualFold(g.Name, p.Name) {
				return errors.New("название уже занято")
			}
			if !p.Overlap {
				for _, id := range slices.Concat(g.Nodes, g.Services) {
					if seen[id] {
						return fmt.Errorf("есть пересечение с группой «%s». Подтвердите добавление", g.Name)
					}
				}
			}
		}
		if index < 0 {
			p.ID = token()[:16]
			h.d.Groups = append(h.d.Groups, p.collection)
		} else {
			h.d.Groups[index] = p.collection
		}
	}
	h.audit("Изменены группы, привязки или порядок · " + action)
	return nil
}

func localBoot() string {
	raw, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(raw))
}
func (h *Hub) panelNode() string {
	boot := h.hostBoot
	if boot != "" {
		for id, m := range h.d.Machines {
			if m.Report.BootID == boot {
				return id
			}
		}
	}
	return ""
}

type step struct {
	Node, Name, Target, Boot, State, Detail, Key string
	Panel                                        bool
	Since, Sent, Pause                           int64
}
type batch struct {
	Started                      int64
	Name, Op, Status             string
	User, Chat, Message, Created int64
	Width                        int
	Continue, Done               bool
	Steps                        []step
}

func (h *Hub) activeBatch() bool { return h.d.Batch != nil && !h.d.Batch.Done }
func (h *Hub) inPlan(id string) bool {
	if !h.activeBatch() {
		return false
	}
	for _, s := range h.d.Batch.Steps {
		if s.Node == id {
			return true
		}
		if b, ok := h.d.Bindings[id]; ok && b.Node == s.Node && b.Target == s.Target {
			return true
		}
	}
	return false
}
func (h *Hub) prepareBatch(u, chat, msg int64, data []byte) (json.RawMessage, error) {
	var p struct {
		Groups, Nodes, Services []string
		Targets                 []binding
		Op                      string
		Width                   int
		Continue                bool
	}
	if json.Unmarshal(data, &p) != nil || p.Width < 0 || p.Width > 100 {
		return nil, bad
	}
	if p.Op != "reboot" {
		if u != h.Owner || chat < 0 {
			return nil, denied
		}
		if !slices.Contains([]string{"start", "stop", "restart"}, p.Op) {
			return nil, bad
		}
	}
	if h.activeBatch() || h.updating {
		return nil, errors.New("уже выполняется операция")
	}
	b := &batch{Name: "Выбор", User: u, Chat: chat, Message: msg, Op: p.Op, Created: now(), Width: p.Width, Continue: p.Continue}
	if len(p.Groups) > 64 {
		return nil, bad
	}
	if len(p.Groups) > 0 {
		b.Name = ""
		b.Width = 0
		b.Continue = true
		for _, id := range p.Groups {
			i := slices.IndexFunc(h.d.Groups, func(g collection) bool { return g.ID == id })
			if i < 0 {
				return nil, missing
			}
			g := h.d.Groups[i]
			if len(b.Name) > 512 {
				return nil, bad
			}
			if b.Name != "" {
				b.Name += ", "
			}
			b.Name += g.Name
			if b.Width == 0 || g.Width > 0 && g.Width < b.Width {
				b.Width = g.Width
			}
			b.Continue = b.Continue && g.Continue
			p.Nodes = append(p.Nodes, g.Nodes...)
			p.Services = append(p.Services, g.Services...)
		}
	}
	seen := map[string]bool{}
	boot := h.hostBoot
	add := func(id, target string) error {
		n := h.d.Machines[id]
		if n == nil {
			return missing
		}
		key := id + "/" + target
		if seen[key] {
			return nil
		}
		seen[key] = true
		if target != "" && !n.watchedServices()[target] {
			return fmt.Errorf("проверьте привязку %s", target)
		}
		if n.Report.BootID == "" {
			return fmt.Errorf("%s ещё не подключён", n.Name)
		}
		var pause int64
		if target == "" {
			pause = max(0, n.Cool-b.Created)
		}
		b.Steps = append(b.Steps, step{Pause: pause, Node: id, Name: n.Name, Target: target, Boot: n.Report.BootID, Panel: n.Report.BootID == boot, State: "queued", Key: token()[:20]})
		return nil
	}
	if p.Op == "reboot" {
		if boot == "" && !h.Demo {
			return nil, errors.New("не удалось определить Boot ID панели")
		}
		for _, id := range p.Nodes {
			if err := add(id, ""); err != nil {
				return nil, err
			}
		}
	} else {
		for _, v := range p.Targets {
			if v.Target == "" {
				return nil, bad
			}
			if err := add(v.Node, v.Target); err != nil {
				return nil, err
			}
		}
		for _, id := range p.Services {
			v, ok := h.d.Bindings[id]
			if !ok {
				return nil, errors.New("сначала привяжите каждый сервис к службе или контейнеру")
			}
			if err := add(v.Node, v.Target); err != nil {
				return nil, err
			}
		}
	}
	if len(b.Steps) == 0 || len(b.Steps) > 256 {
		return nil, errors.New("выберите от 1 до 256 целей")
	}
	slices.SortStableFunc(b.Steps, func(a, c step) int {
		if a.Panel != c.Panel {
			if a.Panel {
				return 1
			}
			return -1
		}
		if earlier(h.d.Orders["nodes"], a.Node, c.Node, a.Name, c.Name) {
			return -1
		}
		if a.Node == c.Node {
			return 0
		}
		return 1
	})
	k := token()[:20]
	h.tickets[k] = job{ID: k, User: u, Chat: chat, Message: msg, Requested: b.Created, Plan: b}
	return bytesOf(M{"ticket": k, "plan": b}), nil
}
func (h *Hub) confirmBatch(j job, t int64) (json.RawMessage, error) {
	if h.Demo || h.activeBatch() || h.updating || !h.canRun(&j) || j.Plan.Op != "reboot" && j.User != h.Owner {
		return nil, denied
	}
	for _, s := range j.Plan.Steps {
		n := h.d.Machines[s.Node]
		if n == nil || n.Report.BootID != s.Boot || n.Job != nil || busyAgent(n) || s.Target != "" && !n.watchedServices()[s.Target] {
			return nil, errors.New("состояние VPS изменилось")
		}
	}
	h.d.Batch = j.Plan
	h.d.Batch.Started = t
	h.batchNote("Запрос подтверждён")
	h.advance(t)
	if b := h.d.Batch; b.Op == "reboot" && !b.Done {
		h.sendBatchText(b.rebootText(t))
	}
	h.persist()
	return bytesOf(M{"status": h.d.Batch.Status}), nil
}
func (h *Hub) batchNote(detail string) {
	b := h.d.Batch
	ok, fail, skip, paused := 0, 0, 0, 0
	var failed []string
	for _, s := range b.Steps {
		switch s.State {
		case "ok":
			ok++
		case "failed":
			fail++
			if len(failed) < 8 {
				failed = append(failed, s.Name+" "+s.Target)
			}
		case "cooldown":
			paused++
		case "skipped":
			skip++
		}
	}
	b.Status = fmt.Sprintf("%s · %s · ID %d\n%s\nГотово %d из %d · ошибок %d · пропущено %d", b.Name, b.Op, b.User, detail, ok, len(b.Steps), fail, skip+paused)
	if paused > 0 {
		b.Status += fmt.Sprintf(" (из них на паузе %d)", paused)
	}
	if len(failed) > 0 {
		b.Status += "\nОшибки: " + strings.Join(failed, ", ")
	}
	h.audit(b.Status)
	text := b.Status
	if b.Op == "reboot" {
		if !b.Done {
			return
		}
		text = b.rebootText(now())
	}
	h.sendBatchText(text)
}
func (h *Hub) sendBatchText(text string) {
	b := h.d.Batch
	if b.Done && b.Chat == 0 && h.Telegram != "" && h.role(b.User) {
		go h.tg.Notify(h.ctx, b.User, text)
	}
	if b.Chat != 0 && b.Message != 0 && h.Telegram != "" && h.role(b.User) && (b.Chat > 0 || b.Chat == h.d.Settings.Group) {
		select {
		case h.edits <- b.telegramUpdate(now(), text):
		default:
		}
	}
}
func (h *Hub) bootVerified(n *machine, j *job) bool {
	if h.activeBatch() {
		for _, s := range h.d.Batch.Steps {
			if s.Key == j.ID && s.Panel {
				return h.hostBoot == n.Report.BootID && s.Boot != n.Report.BootID
			}
		}
	}
	return true
}
func (h *Hub) batchProgress(n *machine, j *job, phase string, done bool) bool {
	if !h.activeBatch() {
		return false
	}
	for i := range h.d.Batch.Steps {
		s := &h.d.Batch.Steps[i]
		if s.Key != j.ID {
			continue
		}
		s.Detail = phase
		if done {
			s.State = "failed"
			if j.Sent != 0 && n.Report.BootID != j.Boot && n.servicesReady(n.Report.Services) && h.bootVerified(n, j) && phase == bootOK {
				s.State = "ok"
			}
			n.Job = nil
		}
		h.batchNote(n.Name + " · " + phase)
		return true
	}
	return false
}

const bootOK = "ОС перезапущена, агент на связи. Контролируемые службы в норме."

func (h *Hub) advance(t int64) bool {
	if !h.activeBatch() {
		return false
	}
	b := h.d.Batch
	active := map[string]bool{}
	changed, failed := false, false
	allowed := h.role(b.User) && (b.Chat >= 0 || b.Chat == h.d.Settings.Group) && (b.Op == "reboot" || b.User == h.Owner)
	for i := range b.Steps {
		s := &b.Steps[i]
		if s.State == "running" && s.Target != "" && (!allowed || t >= s.Since+120) {
			s.State = "failed"
			s.Detail = "Нет подтверждения или доступ отозван"
			changed = true
		}
		if s.State == "running" {
			active[s.Node] = true
		}
		if s.State == "failed" {
			failed = true
		}
	}
	for i := range b.Steps {
		s := &b.Steps[i]
		if s.State != "queued" {
			continue
		}
		if !allowed || failed && !b.Continue || t > b.Created+86400 {
			s.State = "skipped"
			changed = true
			failed = true
			continue
		}
		if s.Panel && len(active) > 0 || b.Width > 0 && len(active) >= b.Width {
			break
		}
		if active[s.Node] {
			continue
		}
		n := h.d.Machines[s.Node]
		changed = true
		if n == nil || n.Job != nil || busyAgent(n) || n.Report.BootID != s.Boot || n.Last == 0 || t-n.Last >= 3*int64(h.d.Settings.Interval) || s.Target == "" && !n.Report.AllowReboot || s.Target != "" && (!n.Report.Control || !n.watchedServices()[s.Target]) {
			s.State = "failed"
			s.Detail = "VPS недоступен, изменился, занят или нет разрешения"
			failed = true
			continue
		}
		// Check at dispatch because a pause may expire while earlier steps run.
		s.Pause = 0
		if s.Target == "" && n.Cool > t {
			s.State = "cooldown"
			s.Detail = "Пропущен · пауза 5 минут между перезагрузками"
			continue
		}
		s.State = "running"
		s.Since = t
		active[s.Node] = true
		if s.Target == "" {
			n.Cool = t + 300
			n.Job = &job{ID: s.Key, NodeID: s.Node, Boot: s.Boot, User: b.User, Chat: b.Chat, Message: b.Message, Requested: b.Created, Accepted: t}
		}
	}
	if len(active) == 0 {
		b.Done = true
		changed = true
		for _, s := range b.Steps {
			if s.State != "ok" && s.State != "cooldown" {
				failed = true
			}
		}
		if failed {
			h.batchNote("Завершено с ошибками")
		} else if slices.ContainsFunc(b.Steps, func(s step) bool { return s.State == "cooldown" }) {
			h.batchNote("Завершено с пропусками")
		} else {
			h.batchNote("Операция успешно завершена")
		}
	} else if changed {
		h.batchNote("Выполняется")
	}
	return changed
}
func (h *Hub) serviceReply(n *machine, r agent.Report, out *agent.Directive, poll bool, t int64) bool {
	if !h.activeBatch() || h.d.Batch.Op == "reboot" {
		return false
	}
	b := h.d.Batch
	for i := range b.Steps {
		s := &b.Steps[i]
		if s.Node != n.ID || s.State != "running" {
			continue
		}
		if b.User != h.Owner || b.Chat < 0 || r.BootID != s.Boot || t >= s.Since+120 || !n.watchedServices()[s.Target] {
			s.State = "failed"
			s.Detail = "Состояние изменилось"
			return true
		}
		if s.Sent == 0 {
			out.Control = &agent.Control{ID: s.Key, Boot: s.Boot, Target: s.Target, Op: b.Op, Expires: t + 40}
			s.Sent = t
			return true
		}
		if !poll && r.ControlID == s.Key {
			s.State = "failed"
			s.Detail = "Команда не подтверждена"
			want := "running"
			if b.Op == "stop" {
				want = "stopped"
			}
			for _, v := range r.Services {
				if r.ControlOK && v.Kind+":"+v.Name == s.Target && v.State == want {
					s.State = "ok"
					s.Detail = "Состояние подтверждено"
				}
			}
			h.batchNote(n.Name + " · " + s.Detail)
			return true
		}
	}
	return false
}
