package bot

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"zefir/internal/agent"
	"zefir/internal/checks"
)

var commands = map[string][]command{
	"all_private_chats": {
		{"start", "Главное меню"}, {"status", "Сводка и инциденты"}, {"login", "Одноразовый вход в браузере"},
		{"services", "Сервисы и проверки"}, {"add", "Добавить сервис"}, {"import", "Безопасный импорт"},
		{"vps", "Серверы и графики"}, {"register", "Добавить сервер"}, {"ssh", "Установка агента по SSH"},
		{"reboot", "Перезагрузить VPS"}, {"settings", "Расписание, история и бюджет"},
		{"admins", "Администраторы и уведомления"}, {"versions", "Версии и откат"},
		{"cancel", "Завершить ввод"}, {"help", "Список команд"},
	},
	"all_group_chats": {{"reboot", "Выбрать VPS для перезагрузки"}},
}

type nodeSettings struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Units      []string `json:"units"`
	Containers []string `json:"containers"`
	LimitGB    float64  `json:"limitGB"`
	Day        int      `json:"day"`
}
type node struct {
	nodeSettings
	Report agent.Report
	Agent  struct {
		Target, Method, Blocked, Phase, Message string
		Available, Busy                         bool
	}
	Used    uint64
	Last    int64
	History []struct {
		At               int64
		CPU, RAM, RX, TX float64
	}
}
type nodeGroup struct {
	ID, Name string
	Nodes    []string
}
type state struct {
	Groups   []nodeGroup
	Version  string
	Owner    int64
	Admins   []int64
	Settings struct {
		Budget, Interval, Days, Detail, XrayParallel int
		Group                                        int64
		AllowPaid                                    bool
	}
	Quota         checks.Quota
	Contacts      map[int64]string
	Running       map[string]bool
	Services      []checks.Service
	Nodes         []node
	Alerts, Audit []struct {
		Text string
		At   int64
	}
	Release struct {
		Latest, Info, Status string
		Available            *bool
		Previous             []string
		Checked              int64
	}
}

// Tickets are capability references for the UI, not permissions. Do not send
// raw JSON, server identifiers or reboot secrets in Telegram callback_data.
type ticket struct {
	actor, chat, message int64
	thread               int64
	photo                bool
	action, arg          string
	until                time.Time
	form                 string
}
type dialog struct {
	nonce    string
	field    string
	until    time.Time
	service  checks.Config
	id       string
	node     nodeSettings
	original string
	changes  payload
}
type screen struct {
	ctx                      context.Context
	bot                      *Bot
	actor, chat, msg, thread int64
	photo                    bool
	data                     state
	pending                  map[string]ticket
}

func (b *Bot) expire() {
	now := time.Now()
	for k, t := range b.actions {
		if !t.until.After(now) {
			delete(b.actions, k)
		}
	}
	for k, d := range b.dialogs {
		if !d.until.After(now) {
			delete(b.dialogs, k)
		}
	}
}

func (s *screen) owner() bool { return s.actor == s.data.Owner }
func (s *screen) group() bool { return s.chat < 0 }
func (s *screen) call(action string, in, out any) error {
	if in == nil {
		in = payload{}
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return errors.New("не удалось подготовить запрос")
	}
	body, err := s.bot.dispatch(s.ctx, s.actor, s.chat, s.msg, action, raw)
	if err != nil {
		return err
	}
	if out != nil && json.Unmarshal(body, out) != nil {
		return errors.New("панель вернула неполный ответ")
	}
	return nil
}

func (s *screen) btn(label, action, arg string) button {
	key := "z" + rand.Text()
	if s.pending == nil {
		s.pending = map[string]ticket{}
	}
	t := ticket{actor: s.actor, chat: s.chat, action: action, arg: arg, until: time.Now().Add(15 * time.Minute)}
	if !s.group() && isFormAction(action) {
		if d := s.bot.dialogs[s.actor]; d != nil {
			t.form = d.nonce
		}
	}
	s.pending[key] = t
	v := button{Text: clampText(label, 56), Data: key}
	switch action {
	case "batch", "reboot":
		v.Text = label
	case "singles":
		v.Style = "primary"
	case "confirm", "delete", "executeUpdate", "confirmAgent", "revoke":
		v.Style = "danger"
	case "save", "applySettings", "nodeSave":
		v.Style = "success"
	}
	return v
}
func (s *screen) mini(label, path string) button {
	return button{Text: label, WebApp: map[string]string{"url": s.bot.panel + "/" + path}, Style: "primary"}
}
func (s *screen) nav() row { return row{s.btn("‹ В меню", "menu", "")} }

func (s *screen) show(text string, k keyboard) bool {
	return s.showBanner(text, k, "")
}
func (s *screen) showBanner(text string, k keyboard, art string) bool {
	if s.photo {
		return s.bindMessage(s.bot.caption(s.ctx, s.chat, s.msg, text, k))
	}
	id, err := s.bot.show(s.ctx, s.chat, s.msg, s.thread, text, k, art)
	return s.bindMessage(id, err)
}
func (s *screen) bindMessage(id int64, err error) bool {
	if err != nil || id <= 0 {
		log.Printf("telegram message: %v", err)
		return false
	}
	for key, v := range s.bot.actions {
		if v.chat == s.chat && v.message == id {
			delete(s.bot.actions, key)
		}
	}
	s.msg = id
	s.bot.ExpireReply(s.chat, id)
	for key, v := range s.pending {
		v.message = id
		v.photo, v.thread = s.photo, s.thread
		s.bot.actions[key] = v
	}
	s.pending = nil
	return true
}

// RebootPause contains only the remaining seconds, safe to show in group chats.
type RebootPause int64

func (d RebootPause) Error() string {
	return fmt.Sprintf("Повторная перезагрузка доступна через %d мин %02d с.", d/60, d%60)
}

func (s *screen) failure(err error) {
	var pause RebootPause
	if errors.As(err, &pause) {
		s.show("⏳ "+pause.Error(), nil)
		return
	}
	if s.group() {
		// The group sees no backend details, host addresses, or diagnostics.
		s.show("⚠️ Проверьте доступ к VPS и срок подтверждения.", nil)
		return
	}
	s.show("Не удалось выполнить действие. "+clampText(err.Error(), 300), keyboard{s.nav()})
}
func (s *screen) ack(cb *callback, text string) {
	p := payload{"callback_query_id": cb.ID}
	if text != "" {
		p["text"] = text
	}
	_ = s.bot.call(s.ctx, "answerCallbackQuery", p, nil)
}

func (b *Bot) handle(ctx context.Context, u update) {
	b.expire()
	s := &screen{bot: b, ctx: ctx}
	var action, arg string
	var interactive bool
	if cb := u.Callback; cb != nil {
		m := cb.Message
		if m == nil || m.ID <= 0 || m.Date == 0 || cb.From.Bot || cb.From.ID <= 0 {
			s.ack(cb, "Кнопка недоступна")
			return
		}
		s.ctx = context.WithValue(ctx, originKey{}, origin{from: cb.From, title: m.Chat.Title})
		s.actor = cb.From.ID
		s.chat = m.Chat.ID
		s.msg = m.ID
		if s.chat > 0 && m.Chat.Type == "private" && s.chat == s.actor && cb.Data == "menu" {
			action = "menu"
			s.msg = 0 // Leave the original alert in the history.
		} else {
			t, ok := b.actions[cb.Data]
			if !ok || t.actor != s.actor || t.chat != s.chat || t.message != s.msg {
				s.ack(cb, "Откройте своё меню заново")
				return
			}
			if t.form != "" {
				d := b.dialogs[s.actor]
				if d == nil || d.nonce != t.form {
					s.ack(cb, "Эта форма уже закрыта")
					return
				}
			}
			action, arg = t.action, t.arg
			s.photo, s.thread = t.photo, t.thread
			if s.photo && action == "menu" {
				s.photo, s.msg = false, 0
			}
			delete(b.actions, cb.Data)
		}
		s.ack(cb, "")
	} else if m := u.Message; m != nil {
		age := time.Now().Unix() - m.Date
		if m.From.Bot || m.From.ID < 1 || len(m.Sender) > 0 || len(m.Forward) > 0 || len(m.Via) > 0 || age > 120 || age < -30 {
			return
		}
		s.actor = m.From.ID
		s.chat = m.Chat.ID
		if m.Topic {
			s.thread = m.Thread
		}
		if !(m.Chat.Type == "private" && s.chat == s.actor) && !((m.Chat.Type == "group" || m.Chat.Type == "supergroup") && s.chat < 0) {
			return
		}
		body := strings.TrimSpace(m.Text)
		if body == "" {
			return
		}
		if strings.HasPrefix(body, "/") {
			word := strings.Fields(body)[0]
			cmd, target, mention := strings.Cut(strings.ToLower(word[1:]), "@")
			if mention && !strings.EqualFold(b.username, target) {
				return
			}
			action = cmd
			if !s.group() && cmd != "" {
				defer b.removeCommand(ctx, s.chat, m.ID)
			}
			arg = strings.TrimSpace(body[len(word):])
			if s.group() && action == "chatid" {
				// Bootstrap an allowlisted chat without leaking any configuration
				// into a group. No group action is dispatched.
				s.chat = s.actor
				if err := s.call("state", nil, &s.data); err == nil && s.owner() {
					_, _ = b.Send(ctx, s.actor, fmt.Sprintf("ID группы — %d. Для разрешения перезагрузок из этой группы отправьте мне команду в личном чате.\n\n/group %d", m.Chat.ID, m.Chat.ID))
				}
				return
			}
			if s.group() && action != "reboot" {
				return
			}
			if !s.group() && action == "id" {
				_, _ = b.Send(ctx, s.chat, fmt.Sprintf("Ваш Telegram ID — %d", s.actor))
				return
			}
		} else {
			if s.group() || b.dialogs[s.actor] == nil {
				return
			}
			interactive = true
			arg = body
		}
		if !s.group() && containsSecret(body) {
			// Best effort deletion of a link pasted by mistake. Never echo it.
			if !strings.HasPrefix(body, "/") || action == "" {
				b.removeCommand(ctx, s.chat, m.ID)
			}
			_, _ = b.Send(ctx, s.chat, "Ссылки, пароли и ключи вводите только в защищённой форме панели. Для импорта откройте /import, для установки агента — /ssh.")
			return
		}
	} else {
		return
	}
	if s.actor <= 0 || s.chat == 0 || (!s.group() && s.actor != s.chat) {
		return
	}
	if err := s.call("state", nil, &s.data); err != nil {
		if !s.group() {
			delete(b.dialogs, s.actor)
			_, _ = b.Send(ctx, s.chat, fmt.Sprintf("Доступ к панели не подтверждён. Ваш Telegram ID — %d. Для доступа обратитесь к владельцу.", s.actor))
		}
		return
	}
	if interactive {
		s.input(arg)
		return
	}
	if u.Callback == nil {
		if s.group() && action == "reboot" {
			defer b.removeCommand(ctx, s.chat, u.Message.ID)
		}
		if !s.group() {
			delete(b.dialogs, s.actor)
		}
		s.command(action, arg)
	} else {
		s.route(action, arg)
	}
}

func containsSecret(text string) bool {
	lower := strings.ToLower(text)
	for _, mark := range []string{"://", "t.me/proxy", "t.me/socks", "secret=", "-----begin ", "password=", "token="} {
		if strings.Contains(lower, mark) {
			return true
		}
	}
	return false
}

// Slash commands deliberately cannot invoke internal confirmation handlers.
func (s *screen) command(cmd, arg string) {
	if s.group() && cmd != "reboot" {
		return
	}
	switch cmd {
	case "start", "status", "menu", "cancel":
		s.home()
	case "help":
		s.help()
	case "login", "admins", "versions", "settings", "add", "register", "import", "ssh":
		s.route(cmd, "")
	case "services", "vps":
		s.route(cmd, "0")
	case "reboot", "node", "editnode", "deletenode":
		if n := s.lookupNode(arg); arg != "" && n != nil {
			s.route(cmd, n.ID)
		} else if cmd == "reboot" {
			s.rebootMenu(0)
		} else {
			s.nodes(0)
		}
	case "service", "edit", "delete", "check":
		v := s.lookupService(arg)
		if v == nil {
			s.services(0)
			return
		}
		if cmd == "delete" {
			cmd = "askDelete"
		}
		s.route(cmd, v.ID)
	case "grant", "revoke", "test", "group", "set":
		if cmd == "test" && arg == "" {
			arg = strconv.FormatInt(s.actor, 10)
		}
		if cmd == "set" {
			parts := strings.Fields(arg)
			if len(parts) != 2 {
				s.settings()
				return
			}
			cmd, arg = parts[0], parts[1]
			if !configKey(cmd) {
				s.settings()
				return
			}
		}
		s.configure(cmd, arg)
	case "update":
		s.releaseAction("update", s.data.Release.Latest)
	case "rollback":
		s.releaseAction("rollback", arg)
	default:
		s.help()
	}
}

func (s *screen) route(action, arg string) {
	if s.group() && !slices.Contains([]string{"reboots", "singles", "singlePage", "reboot", "batch", "cancel", "confirm"}, action) {
		return
	}
	if !s.group() && !isFormAction(action) {
		delete(s.bot.dialogs, s.actor)
	}
	page, _ := strconv.Atoi(arg)
	switch action {
	case "menu":
		s.home()
	case "help":
		s.help()
	case "login":
		s.login()
	case "alerts":
		s.alerts(page)
	case "audit":
		s.audit(page)
	case "services":
		s.services(page)
	case "service", "check", "edit", "askDelete", "delete", "pause", "history":
		s.target(action, arg)
	case "add":
		s.editService(nil)
	case "register":
		s.configure("register", "")
	case "reboots":
		s.rebootMenu(page)
	case "singles":
		s.rebootServers(0, page)
	case "singlePage":
		server, parent, _ := strings.Cut(arg, ":")
		index, _ := strconv.Atoi(server)
		back, _ := strconv.Atoi(parent)
		s.rebootServers(index, back)
	case "batch":
		var plan struct {
			Ticket string
			Plan   struct {
				Name  string
				Steps []struct {
					Name  string
					Pause int64
					Panel bool
				}
				Width    int
				Continue bool
			}
		}
		if err := s.call("batch", payload{"groups": []string{arg}, "op": "reboot"}, &plan); err != nil {
			s.failure(err)
			return
		}
		if plan.Ticket == "" {
			s.failure(errors.New("запрос на перезагрузку группы не создан"))
			return
		}
		cancel := func() {
			_ = s.call("cancel", payload{"ticket": plan.Ticket}, nil)
		}
		if len(plan.Plan.Steps) == 0 {
			cancel()
			s.failure(errors.New("в группе нет серверов для перезагрузки"))
			return
		}
		var names []string
		for _, v := range plan.Plan.Steps {
			label := v.Name
			if v.Panel {
				label += " (панель, последней)"
			}
			if v.Pause > 0 {
				names = append(names, fmt.Sprintf("⏳ %s · пауза %d:%02d", label, v.Pause/60, v.Pause%60))
				continue
			}
			names = append(names, "▫️ "+label)
		}
		body := "🔄 " + plan.Plan.Name + " · перезагрузить?\n\n" + strings.Join(names, "\n") + "\n"
		if plan.Plan.Width == 1 {
			body += "\nПо очереди"
		} else if plan.Plan.Width == 0 {
			body += "\nОдновременно"
		} else {
			body += fmt.Sprintf("\nПо %d за раз", plan.Plan.Width)
		}
		if plan.Plan.Continue {
			body += " · продолжить при ошибке"
		} else {
			body += " · остановиться при ошибке"
		}
		body += "\n⏳ 60 секунд · связь временно прервётся"
		// Never ask the user to confirm a batch if any target would be hidden.
		if len(utf16.Encode([]rune(body))) > 3600 {
			cancel()
			k := keyboard{{s.btn("‹ К выбору", "reboots", "0")}}
			if !s.group() {
				k = append(k, s.nav())
			}
			s.show("Список серверов не помещается в сообщение. Для подтверждения откройте панель.", k)
			return
		}
		if s.photo && !fitsCaption(body) {
			// A photo caption is shorter than a text message. Never truncate
			// the list or transfer a ticket bound to the old message ID.
			cancel()
			if !s.show("Полный список серверов будет в отдельном сообщении.", nil) {
				return
			}
			s.photo, s.msg = false, 0
			if s.show("Готовлю список серверов для подтверждения…", nil) {
				s.route("batch", arg)
			}
			return
		}
		if !s.show(body, keyboard{{s.btn("Перезагрузить", "confirm", plan.Ticket), s.btn("Отмена", "cancel", plan.Ticket)}}) {
			cancel()
		}
	case "vps":
		s.nodes(page)
	case "node", "editnode", "deletenode", "removeNode", "metrics", "reboot":
		s.server(action, arg)
	case "askAgent", "confirmAgent":
		s.upgradeAgent(action, arg)
	case "confirm", "cancel":
		s.finishReboot(action, arg)
	case "ssh", "import":
		s.secureForm(action)
	case "admins":
		s.admins()
	case "configure":
		s.configure(arg, "")
	case "askRevoke":
		s.configure("revoke", arg)
	case "test":
		s.configure("test", arg)
	case "settings":
		s.settings()
	case "versions", "refresh":
		s.versions(action == "refresh")
	case "update", "rollback":
		s.releaseAction(action, arg)
	case "executeUpdate":
		s.executeUpdate(arg)
	case "field", "input", "save", "nodeSave", "applySettings", "choice", "review":
		s.edit(action, arg)
	default:
		s.home()
	}
}

func (s *screen) home() {
	title := fmt.Sprintf("Zefir Hub · %s\n\n", s.data.Version)
	if len(s.data.Alerts) == 0 {
		title += "🟢 Нет инцидентов"
	} else {
		title += fmt.Sprintf("⚠️ Активные инциденты · %d", len(s.data.Alerts))
		for _, a := range s.data.Alerts[:min(3, len(s.data.Alerts))] {
			title += "\n• " + clampText(a.Text, 115)
		}
	}
	title += fmt.Sprintf("\n\n📡 Сервисы · %d\n🖥 VPS · %d\n🌐 Globalping · %d/%d за час", len(s.data.Services), len(s.data.Nodes), s.data.Quota.Used, s.data.Settings.Budget)
	k := keyboard{
		{s.mini("Открыть Mini App", ""), s.btn("Вход в браузере", "login", "")},
		{s.btn("Инциденты", "alerts", "0"), s.btn("Обновить", "menu", "")},
		{s.btn("Сервисы", "services", "0"), s.btn("Серверы", "vps", "0")},
		{s.btn("Настройки", "settings", ""), s.btn("Доступ", "admins", "")},
		{s.btn("Версии", "versions", ""), s.btn("Журнал", "audit", "0"), s.btn("Команды", "help", "")},
	}
	s.showBanner(title, k, "tg-overview.jpg")
}
func (s *screen) help() {
	text := "Zefir.ink HUB  ·  Команды\n\n/start — сводка\n/login — разовый вход\n/id — ваш ID\n/cancel — выйти из диалога\n\n/services — проверки\n/add — новый сервис\n/import — защищённый импорт\n/service, /edit, /check, /delete — добавьте имя или ID сервиса\n\n/vps — серверы\n/ssh — установка по SSH\n/register — регистрация агента\n/node, /editnode, /deletenode, /reboot — добавьте псевдоним или ID VPS\n\n/settings — настройки\n/set interval 30 — период отчётов в секундах. Другие поля — days и detail\n/admins — доступ\n/test — проверка доставки\n/versions — версии"
	if s.owner() {
		text += "\n\nВладелец\n/grant, /revoke — добавьте Telegram ID\n/group — разрешённая группа\n/set budget 250 — тесты за час\n/set allowPaid false — платный расход\n/update — последняя стабильная версия\n/rollback — добавьте номер версии"
	}
	s.show(text, keyboard{s.nav()})
}
func (s *screen) login() {
	var result struct{ URL string }
	if err := s.call("login", nil, &result); err != nil {
		s.failure(err)
		return
	}
	if !strings.HasPrefix(result.URL, s.bot.panel+"/") {
		s.failure(errors.New("проверьте адрес панели"))
		return
	}
	s.show("Одноразовая ссылка действует 60 секунд. Не пересылайте её. После перехода вы войдёте в панель.", keyboard{
		{{Text: "Войти в панель", URL: result.URL, Style: "primary"}},
		{s.btn("Новая ссылка", "login", "")}, s.nav(),
	})
}
func (s *screen) secureForm(action string) {
	caption, path := "Импорт списка или подписки", "#services"
	note := "Вставьте ссылку, список или подписку в защищённую форму. Проверьте публичные поля перед сохранением. По одному сервисы можно добавить командой /add."
	if action == "ssh" {
		if !s.owner() {
			s.failure(errors.New("установку по SSH проводит владелец, для подключения по коду выберите /register"))
			return
		}
		caption, path = "Установка агента", "#nodes"
		note = "Введите пароль root или приватный ключ только в защищённой форме. Сверьте отпечаток ключа сервера. Для самостоятельной установки выберите /register."
	}
	s.show(caption+"\n\n"+note+"\n\nНе отправляйте секреты в Telegram.", keyboard{
		{s.mini(caption, path)}, {s.btn("Войти в браузере", "login", "")}, s.nav(),
	})
}
