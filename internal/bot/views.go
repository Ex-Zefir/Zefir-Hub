package bot

import (
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"

	"zefir/internal/checks"
)

func date(ts int64) string {
	if ts <= 0 {
		return "нет данных"
	}
	return time.Unix(ts, 0).UTC().Format("02.01 15:04 UTC")
}
func size(v float64) string {
	if v < 0 {
		return "—"
	}
	units := []string{"Б", "КиБ", "МиБ", "ГиБ", "ТиБ", "ПиБ"}
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}
func pct(v float64) string {
	if v < 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", v)
}
func ratio(n, d uint64) string {
	if d == 0 {
		return "—"
	}
	return pct(100 * float64(n) / float64(d))
}
func val(v *float64, suffix string) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprintf("%.1f%s", *v, suffix)
}
func yes(v bool) string {
	if v {
		return "да"
	}
	return "нет"
}
func dot(v string) string {
	switch v {
	case "up":
		return "🟢"
	case "down":
		return "🔴"
	case "partial":
		return "🟠"
	}
	return "⚪"
}
func spark(values []float64, ceiling float64) string {
	chars := []rune("▁▂▃▄▅▆▇█")
	if len(values) == 0 {
		return "нет замеров"
	}
	if ceiling <= 0 {
		for _, v := range values {
			ceiling = max(ceiling, v)
		}
	}
	var out strings.Builder
	for _, v := range values {
		if v < 0 {
			out.WriteString("·")
			continue
		}
		out.WriteRune(chars[min(7, max(0, int(math.Round(v*7/max(ceiling, 0.001)))))])
	}
	return out.String()
}

const pageSize = 8

func (s *screen) page(action string, page, total int) (int, int, row) {
	return s.pageWithSuffix(action, page, total, "")
}

func (s *screen) pageWithSuffix(action string, page, total int, suffix string) (int, int, row) {
	last := max(0, (total-1)/pageSize)
	page = min(last, max(0, page))
	var controls row
	if page > 0 {
		controls = append(controls, s.btn("‹ Назад", action, strconv.Itoa(page-1)+suffix))
	}
	if page < last {
		controls = append(controls, s.btn("Далее ›", action, strconv.Itoa(page+1)+suffix))
	}
	return page * pageSize, min(total, (page+1)*pageSize), controls
}
func (s *screen) alerts(p int) {
	s.events("alerts", "⚠️ Открытые инциденты", p, s.data.Alerts)
}
func (s *screen) audit(p int) { s.events("audit", "Журнал операций", p, s.data.Audit) }
func (s *screen) events(action, title string, p int, events []struct {
	Text string
	At   int64
}) {
	a, z, r := s.page(action, p, len(events))
	body := fmt.Sprintf("%s · %d", title, len(events))
	if len(events) == 0 {
		body += "\n\nЗдесь пока нет записей."
	}
	for _, ev := range events[a:z] {
		body += "\n\n" + date(ev.At) + "\n" + clampText(ev.Text, 285)
	}
	var k keyboard
	if len(r) > 0 {
		k = append(k, r)
	}
	s.show(body, append(k, row{s.btn("Обновить", action, strconv.Itoa(p))}, s.nav()))
}
func (s *screen) budget(delta int) string {
	q := s.data.Quota
	forecast := delta
	for _, c := range s.data.Services {
		forecast += c.Estimate()
	}
	sum := fmt.Sprintf("Globalping · до %d тестов/ч\nИспользовано %d из %d", forecast, q.Used, s.data.Settings.Budget)
	if q.Remaining >= 0 && q.At > 0 {
		sum += fmt.Sprintf(" · в API осталось %d", q.Remaining)
	}
	if forecast > s.data.Settings.Budget {
		sum += "\n⚠️ Прогноз превышает часовой бюджет"
	}
	if q.Limit > 0 && forecast > q.Limit {
		sum += "\n⚠️ Прогноз выше бесплатной квоты"
	}
	return sum
}

func (s *screen) lookupService(name string) *checks.Service {
	var found *checks.Service
	for i, c := range s.data.Services {
		if c.ID == name {
			return &s.data.Services[i]
		}
		if strings.EqualFold(name, c.Name) {
			if found != nil {
				return nil
			}
			found = &s.data.Services[i]
		}
	}
	return found
}
func (s *screen) services(p int) {
	list := s.data.Services
	a, z, nav := s.page("services", p, len(list))
	var k keyboard
	for _, c := range list[a:z] {
		icon := dot(c.State())
		if c.Paused {
			icon = "⏸"
		}
		k = append(k, row{s.btn(icon+" "+c.Name+" · "+strings.ToUpper(c.Method), "service", c.ID)})
	}
	if len(nav) > 0 {
		k = append(k, nav)
	}
	if s.owner() {
		k = append(k, row{s.mini("Xray-core · настроить в Mini App", "#services")})
	}
	k = append(k, row{s.btn("＋ Добавить", "add", ""), s.btn("Импорт", "import", "")}, s.nav())
	s.show(fmt.Sprintf("Сервисы · %d\nGlobalping проверяет вход, Xray-core — HTTPS через исходящее.\n\n%s", len(list), s.budget(0)), k)
}

func endpoint(c checks.Config) string {
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	if c.SNI != "" && c.Method == "https" {
		addr += "\nSNI · " + c.SNI
	}
	return addr
}
func (s *screen) target(action, arg string) {
	c := s.lookupService(arg)
	if c == nil {
		s.failure(errors.New("сервис не найден"))
		return
	}
	id := c.ID
	switch action {
	case "check":
		if err := s.call("check", payload{"id": id}, nil); err != nil {
			s.failure(err)
			return
		}
		s.show("Запрошена проверка сети · "+c.Name+"\nОбновите результат через несколько секунд.", keyboard{{s.btn("Показать результат", "service", id)}, s.nav()})
	case "edit":
		if c.Method == "xray" {
			s.show("Выберите исходящее в Mini App.", keyboard{{s.mini("Сервисы", "#services")}, s.nav()})
			return
		}
		s.editService(c)
	case "pause":
		v := c.Config
		v.Paused = !v.Paused
		d := &dialog{service: v, id: c.ID, original: snapshot(c.Config)}
		s.review(d)
	case "askDelete":
		s.show("Удалить сервис «"+c.Name+"» и его историю?", keyboard{{s.btn("Удалить", "delete", id), s.btn("Отмена", "service", id)}})
	case "delete":
		if err := s.call("deleteService", payload{"id": id}, nil); err != nil {
			s.failure(err)
			return
		}
		s.show("Сервис удалён.", keyboard{{s.btn("Все сервисы", "services", "0")}, s.nav()})
	case "history":
		var symbols strings.Builder
		var times []float64
		list := c.History[max(0, len(c.History)-24):]
		for _, h := range list {
			sym := map[string]string{"up": "●", "down": "×", "partial": "◐"}[h.State]
			if sym == "" {
				sym = "·"
			}
			symbols.WriteString(sym)
			ms := h.Ms
			if h.State == "down" || h.State == "unknown" {
				ms = -1
			}
			times = append(times, ms)
		}
		body := fmt.Sprintf("%s · последние замеры\n\n%s\n● доступно   ◐ частично   × недоступно   · нет данных\n\nОтклик\n%s\n", c.Name, symbols.String(), spark(times, 0))
		for i := len(list) - 1; i >= max(0, len(list)-6); i-- {
			x := list[i]
			body += "\n" + dot(x.State) + " " + date(x.At)
			if x.Ms > 0 {
				body += fmt.Sprintf("  %.0f мс", x.Ms)
			}
		}
		s.show(body, keyboard{{s.btn("‹ Сервис", "service", id)}, s.nav()})
	default:
		body := fmt.Sprintf("%s %s\n%s · ID %s\n%s · %s\n%s\n\nКаждые %d мин · %d точек на регион\nПубличная карточка · %s\nПоследний замер · %s", dot(c.State()), c.Name, checks.Label(c.State()), id, c.Kind, strings.ToUpper(c.Method), endpoint(c.Config), c.Interval, c.Probes, yes(c.Public), date(c.Last))
		if c.Method == "xray" {
			body = fmt.Sprintf("%s %s\n%s · ID %s\nXray-core · %s · %s\n%s\n\nHTTPS с VPS панели каждые %d мин\nПубличная карточка · %s\nПоследний замер · %s", dot(c.State()), c.Name, checks.Label(c.State()), id, c.Source, c.Kind, endpoint(c.Config), c.Interval, yes(c.Public), date(c.Last))
		}
		if c.Paused {
			body += "\n⏸ Расписание приостановлено"
		}
		if s.data.Running[id] {
			body += "\nВыполняется проверка"
		}
		if len(c.Results) == 0 && c.Method != "xray" {
			body += "\n" + strings.Join(c.Regions, ", ")
		}
		for _, r := range c.Results {
			body += fmt.Sprintf("\n\n%s %s · %s\nОтветили %d из %d", dot(r.State), r.Region, checks.Label(r.State), r.OK, r.Total)
			if r.OK > 0 {
				body += fmt.Sprintf(" · %.0f мс", r.Ms)
			}
			if r.TLS != "" {
				body += fmt.Sprintf("\n%s · доверенных %d", r.TLS, r.Trusted)
			}
			if r.Expires != "" {
				body += " · до " + r.Expires
			}
			if r.Incident {
				body += "\n⚠️ Инцидент с " + date(r.Since)
			}
			if r.Note != "" {
				body += "\n" + clampText(r.Note, 135)
			}
		}
		pause := "Приостановить"
		if c.Paused {
			pause = "Возобновить"
		}
		if c.Method == "xray" && !s.owner() {
			s.show(body, keyboard{{s.btn("Проверить", "check", id), s.btn("История", "history", id)}, s.nav()})
			return
		}
		s.show(body, keyboard{
			{s.btn("Проверить сеть", "check", id), s.btn("Обновить", "service", id)},
			{s.btn("Изменить", "edit", id), s.btn("История", "history", id)},
			{s.btn(pause, "pause", id), s.btn("Удалить", "askDelete", id)},
			{s.btn("‹ Сервисы", "services", "0"), s.btn("Меню", "menu", "")},
		})
	}
}

func (s *screen) lookupNode(name string) *node {
	var found *node
	for i, n := range s.data.Nodes {
		if name == n.ID {
			return &s.data.Nodes[i]
		}
		if strings.EqualFold(name, n.Name) {
			if found != nil {
				return nil
			}
			found = &s.data.Nodes[i]
		}
	}
	return found
}

func (s *screen) rebootMenu(p int) {
	// The panel orders both lists. A group containing only service checks
	// must not occupy a slot or create an empty page of reboot targets.
	var groups []nodeGroup
	for _, g := range s.data.Groups {
		if len(g.Nodes) > 0 {
			groups = append(groups, g)
		}
	}
	a, z, nav := s.page("reboots", p, len(groups))
	var k keyboard
	for _, g := range groups[a:z] {
		k = append(k, row{s.btn(g.Name, "batch", g.ID)})
	}
	if len(nav) != 0 {
		k = append(k, nav)
	}
	k = append(k, row{s.btn("Отдельные серверы", "singles", strconv.Itoa(a/pageSize))})
	s.showReboot("", k)
}

func (s *screen) rebootServers(p, back int) {
	parent := strconv.Itoa(back)
	list := s.data.Nodes
	a, z, nav := s.pageWithSuffix("singlePage", p, len(list), ":"+parent)
	var k keyboard
	for _, n := range list[a:z] {
		k = append(k, row{s.btn(n.Name, "reboot", n.ID)})
	}
	if len(nav) != 0 {
		k = append(k, nav)
	}
	k = append(k, row{s.btn("‹ К выбору", "reboots", parent)})
	title := "Выберите сервер для перезагрузки"
	if len(list) == 0 {
		title = "Нет доступных серверов."
	}
	s.showReboot(title, k)
}

func (s *screen) nodes(p int) {
	list := s.data.Nodes
	title := fmt.Sprintf("Серверы · %d", len(list))
	if len(list) == 0 {
		title = "VPS пока не зарегистрированы."
	}
	a, z, nav := s.page("vps", p, len(list))
	var k keyboard
	for _, n := range list[a:z] {
		label := "⚪ " + n.Name
		if n.Last != 0 {
			if time.Now().Unix()-n.Last >= 3*int64(s.data.Settings.Interval) {
				label = "🔴 " + n.Name
			} else {
				label = "🟢 " + n.Name + " · CPU " + pct(n.Report.CPU)
			}
		}
		k = append(k, row{s.btn(label, "node", n.ID)})
	}
	if len(nav) > 0 {
		k = append(k, nav)
	}
	r := row{s.btn("＋ Подключить", "register", "")}
	if s.owner() {
		r = append(r, s.btn("Через SSH", "ssh", ""))
	}
	s.show(title, append(k, r, s.nav()))
}

func (s *screen) server(action, arg string) {
	n := s.lookupNode(arg)
	if n == nil {
		s.failure(errors.New("сервер не найден"))
		return
	}
	id := n.ID
	switch action {
	case "reboot":
		s.prepareReboot(n)
	case "editnode":
		s.editNode(n)
	case "deletenode":
		s.show("Отключить агент «"+n.Name+"» и удалить его историю? Службу на VPS потребуется удалить отдельно.", keyboard{{s.btn("Удалить", "removeNode", id), s.btn("Отмена", "node", id)}})
	case "removeNode":
		if err := s.call("deleteNode", payload{"id": id}, nil); err != nil {
			s.failure(err)
			return
		}
		s.show("Сервер удалён из панели.", keyboard{{s.btn("Серверы", "vps", "0")}, s.nav()})
	case "metrics":
		list := n.History[max(0, len(n.History)-26):]
		var cpu, ram, rx, tx []float64
		for _, h := range list {
			cpu = append(cpu, h.CPU)
			ram = append(ram, h.RAM)
			rx = append(rx, h.RX)
			tx = append(tx, h.TX)
		}
		body := n.Name + " · история"
		if len(list) > 0 {
			body += "\n" + date(list[0].At) + " — " + date(list[len(list)-1].At)
		}
		body += fmt.Sprintf("\n\nCPU · 0–100%%\n%s\n\nПамять · 0–100%%\n%s\n\nВходящий трафик\n%s\n\nИсходящий трафик\n%s", spark(cpu, 100), spark(ram, 100), spark(rx, 0), spark(tx, 0))
		s.show(body, keyboard{{s.btn("‹ Сервер", "node", id), s.btn("Обновить", "metrics", id)}, s.nav()})
	default:
		r := n.Report
		body := fmt.Sprintf("%s · ID %s\nПоследний отчёт · %s", n.Name, n.ID, date(n.Last))
		k := keyboard{{s.btn("Графики", "metrics", id), s.btn("Обновить", "node", id)}, {s.btn("Настроить", "editnode", id), s.btn("Отключить", "deletenode", id)}}
		if n.Last != 0 {
			body += fmt.Sprintf("\nАгент %s · %s · работает %d д %d ч", r.Version, r.Arch, r.Uptime/86400, (r.Uptime/3600)%24)
			status, controls := s.agentStatus(n)
			body += status
			if len(controls) > 0 {
				k = append(k, controls)
			}
			body += fmt.Sprintf("\n\nCPU %s · нагрузка %.2f / %.2f / %.2f\nОЗУ доступно %s из %s\nSwap свободно %s из %s", pct(r.CPU), r.Load1, r.Load5, r.Load15, size(float64(r.MemAvail)), size(float64(r.MemTotal)), size(float64(r.SwapFree)), size(float64(r.SwapTotal)))
			body += fmt.Sprintf("\n\nСеть · ↓ %s/с   ↑ %s/с\nСоединений %d · до панели %s\nПовторные передачи TCP · %s\nЗа месяц %s", size(r.RXRate), size(r.TXRate), r.Connections, val(r.LatencyMS, " мс"), val(r.LossPct, "%"), size(float64(n.Used)))
			if n.LimitGB > 0 {
				body += " · остаток " + size(max(0, n.LimitGB*(1<<30)-float64(n.Used)))
			}
			for _, d := range r.Disks {
				body += fmt.Sprintf("\n\n%s · свободно %s из %s\nСвободно inode %s · загрузка %s", d.Mount, size(float64(d.Free)), size(float64(d.Total)), ratio(d.InodesFree, d.Inodes), pct(d.Busy))
			}
			for _, v := range r.Services {
				body += fmt.Sprintf("\n\n%s · %s · %s\nCPU %s · память %s", v.Name, v.Kind, v.State, pct(v.CPU), size(float64(v.Memory)))
			}
			body += "\n\nПерезагрузка через агент · " + yes(r.AllowReboot)
		}
		if r.AllowReboot && !n.Agent.Busy {
			k = append(k, row{s.btn("Перезагрузить VPS", "reboot", id)})
		}
		s.show(body, append(k, row{s.btn("‹ Серверы", "vps", "0"), s.btn("Меню", "menu", "")}))
	}
}

func (s *screen) agentStatus(n *node) (string, row) {
	a := n.Agent
	text := ""
	if a.Busy {
		text = "\nОбновление агента до " + a.Target
	} else if a.Available {
		text = "\nДоступна версия " + a.Target
	}
	if a.Message != "" {
		if a.Phase == "failed" {
			text += "\nОшибка обновления"
		}
		text += "\n" + clampText(a.Message, 240)
	}
	if a.Blocked != "" {
		return text + "\nОбновление недоступно · " + a.Blocked, nil
	}
	if !a.Available || a.Busy || a.Target == "" || !s.owner() || s.chat != s.actor {
		return text, nil
	}
	if n.Report.Version == "v0.1.0" || a.Method == "ssh" {
		return text + "\nДля первого обновления нужен SSH. Введите пароль или ключ только в Mini App.", row{s.mini("Обновить через SSH в Mini App", "#nodes")}
	}
	if a.Method == "https" {
		return text, row{s.btn("Обновить агента до "+a.Target, "askAgent", n.ID+"\n"+n.Report.Version+"\n"+a.Target)}
	}
	return text, nil
}

func (s *screen) upgradeAgent(action, arg string) {
	if !s.owner() || s.chat != s.actor || s.chat <= 0 {
		return
	}
	id, versions, ok := strings.Cut(arg, "\n")
	from, target, paired := strings.Cut(versions, "\n")
	n := s.lookupNode(id)
	if !ok || !paired || n == nil || n.ID != id {
		s.failure(errors.New("откройте карточку VPS заново"))
		return
	}
	a := n.Agent
	back := row{s.btn("Открыть карточку VPS", "node", id)}
	if n.Last == 0 || !a.Available || a.Busy || a.Blocked != "" || a.Method != "https" ||
		from == "v0.1.0" || from == "" || from != n.Report.Version || target == "" || target != a.Target {
		s.show("Состояние агента изменилось. Проверьте версию в карточке VPS.", keyboard{back})
		return
	}
	if action == "askAgent" {
		s.show("Обновить агента на «"+n.Name+"»?\n\n"+from+" → "+target+"\n\nПанель проверит подпись сборки. Во время перезапуска агента сбор метрик ненадолго прервётся. VPS продолжит работать.", keyboard{
			{s.btn("Установить "+target, "confirmAgent", arg), s.btn("Отмена", "node", id)},
		})
		return
	}
	var result struct{ Status string }
	if err := s.call("updateAgent", payload{"id": id, "version": target}, &result); err != nil {
		s.show("Не удалось обновить агента. "+clampText(err.Error(), 240), keyboard{back})
		return
	}
	s.show("Агент на «"+n.Name+"» → "+target+"\n"+result.Status, keyboard{back, s.nav()})
}

func (s *screen) prepareReboot(n *node) {
	// Both dispatcher calls must use the exact same bot-authored message ID.
	if s.msg == 0 && !s.showReboot("Проверяю доступность «"+n.Name+"»…", nil) {
		return
	}
	var result struct {
		Ticket  string
		Expires int64
	}
	if err := s.call("reboot", payload{"id": n.ID}, &result); err != nil {
		s.failure(err)
		return
	}
	if result.Ticket == "" {
		s.failure(errors.New("запрос не создан"))
		return
	}
	body := fmt.Sprintf("Перезагрузить VPS «%s»?\n\nИнициатор · ID %d\nВсе службы временно прервут работу. Подтвердить может только инициатор в течение 60 секунд. Затем повторная команда на этот VPS будет заблокирована на 5 минут.", n.Name, s.actor)
	if !s.show(body, keyboard{{s.btn("Перезагрузить", "confirm", result.Ticket), s.btn("Отмена", "cancel", result.Ticket)}}) {
		_ = s.call("cancel", payload{"ticket": result.Ticket}, nil)
	}
}
func (s *screen) finishReboot(action, t string) {
	if err := s.call(action, payload{"ticket": t}, nil); err != nil {
		s.failure(err)
		return
	}
	if action == "cancel" {
		s.show("Перезагрузка отменена.", nil)
		return
	}
	// The hub owns subsequent edits, including the accepted status and recovery
	// after a panel restart. A second click must never overwrite that message.
	for key, v := range s.bot.actions {
		if v.chat == s.chat && v.message == s.msg {
			delete(s.bot.actions, key)
		}
	}
}
