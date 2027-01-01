package bot

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"zefir/internal/checks"
)

func isFormAction(action string) bool {
	switch action {
	case "field", "input", "save", "nodeSave", "applySettings", "choice", "review":
		return true
	}
	return false
}
func configKey(k string) bool {
	return slices.Contains([]string{"xrayParallel", "budget", "interval", "days", "detail", "allowPaid", "group"}, k)
}

var prompts = map[string]string{
	"register":     "Пришлите псевдоним VPS для установки через одноразовый код. Название будет видно в разрешённой группе.",
	"grant":        "Пришлите числовой Telegram ID нового администратора. Его можно узнать командой /id в личном чате с ботом.",
	"revoke":       "Пришлите Telegram ID администратора, которому нужно закрыть доступ.",
	"test":         "Пришлите Telegram ID получателя тестового уведомления.",
	"group":        "Пришлите отрицательный Telegram ID разрешённой группы. Значение 0 отключает управление из чата.",
	"xrayParallel": "Сколько проверок Xray-core можно выполнять одновременно? Введите от 1 до 4.",
	"budget":       "Укажите часовой бюджет Globalping в тестах, от 0 до 100 000.",
	"allowPaid":    "Разрешить расход платных кредитов Globalping?",
	"interval":     "Как часто агент отправляет отчёт? Укажите от 5 до 3600 секунд.",
	"detail":       "Укажите интервал между точками на графике VPS, от 5 до 86 400 секунд.",
	"days":         "Сколько дней хранить историю? Укажите от 1 до 365.",
	"name":         "Пришлите название сервиса. Его увидят посетители при публикации.",
	"host":         "Пришлите только публичный IP или домен в ASCII. Не указывайте путь, порт, ссылку или секрет.",
	"port":         "Укажите порт, от 1 до 65535.",
	"sni":          "Пришлите публичное имя TLS в ASCII. Для очистки отправьте «-».",
	"schedule":     "Через сколько минут повторять проверку? Укажите от 1 до 1440.",
	"regions":      "Пришлите до 8 групп точек через запятую. Например RU, DE, RU+AS123+Moscow. RU обозначает пользовательские сети. Тип мобильного подключения не гарантирован.",
	"probes":       "Сколько точек запрашивать на регион? Укажите от 1 до 50.",
	"alias":        "Пришлите новый псевдоним VPS. Название будет видно в разрешённой группе.",
	"units":        "Перечислите службы systemd через запятую. Например nginx.service, ssh.service. Для очистки отправьте «-».",
	"containers":   "Перечислите имена Docker-контейнеров через запятую. Для очистки отправьте «-».",
	"limitGB":      "Укажите лимит трафика в ГиБ. Значение 0 отключает лимит.",
	"day":          "Укажите день начала расчётного месяца, от 1 до 28.",
}
var settingsNames = map[string]string{
	"xrayParallel": "Одновременных проверок Xray-core",
	"budget":       "Тестов в час", "allowPaid": "Платные кредиты", "interval": "Период отчётов, с",
	"days": "Дней истории", "detail": "Интервал точек, с", "group": "ID группы",
}

func (s *screen) startDialog(d *dialog) {
	d.until = time.Now().Add(10 * time.Minute)
	d.nonce = rand.Text()
	s.bot.dialogs[s.actor] = d
}
func (s *screen) prompt(d *dialog, field string) {
	d.field = field
	s.startDialog(d)
	keys := keyboard{}
	if field == "allowPaid" {
		keys = append(keys, row{s.btn("Разрешить", "input", "true"), s.btn("Запретить", "input", "false")})
	}
	if d.service.Kind != "" || d.node.ID != "" {
		keys = append(keys, row{s.btn("‹ К настройкам", "review", "")})
	}
	s.show(prompts[field], append(keys, s.nav()))
}
func (s *screen) configure(key, arg string) {
	if !s.owner() && slices.Contains([]string{"grant", "revoke", "xrayParallel", "budget", "allowPaid", "group"}, key) {
		s.failure(errors.New("только для владельца"))
		return
	}
	if prompts[key] == "" {
		s.settings()
		return
	}
	d := &dialog{field: key}
	if arg == "" {
		s.prompt(d, key)
		return
	}
	s.startDialog(d)
	s.input(arg)
}
func (s *screen) editService(c *checks.Service) {
	if c == nil {
		d := &dialog{service: checks.Config{Kind: "vless-vision", Port: 443, Method: "tcp", Interval: 20, Probes: 3, Regions: []string{"RU"}}}
		s.prompt(d, "name")
		return
	}
	d := &dialog{service: c.Config, id: c.ID, original: snapshot(c.Config)}
	s.review(d)
}
func (s *screen) editNode(n *node) {
	d := &dialog{node: n.nodeSettings, original: snapshot(n.nodeSettings)}
	s.review(d)
}
func snapshot(v any) string { b, _ := json.Marshal(v); return string(b) }

func (s *screen) edit(action, arg string) {
	d := s.bot.dialogs[s.actor]
	if d == nil || !d.until.After(time.Now()) {
		s.failure(errors.New("форма устарела, откройте её заново"))
		return
	}
	switch action {
	case "field":
		switch arg {
		case "kind":
			keys := keyboard{}
			for _, pair := range [][2]string{{"vless-vision", "vless"}, {"grpc", "xhttp"}, {"mt-ee", "mt-dd"}, {"mt", "web"}} {
				keys = append(keys, row{s.btn(pair[0], "choice", pair[0]), s.btn(pair[1], "choice", pair[1])})
			}
			s.show("Выберите транспорт. Бот проверяет только сеть.", append(keys, row{s.btn("‹ Назад", "review", "")}))
			return
		case "public":
			d.service.Public = !d.service.Public
		case "paused":
			d.service.Paused = !d.service.Paused
		case "method":
			if d.service.Method == "tcp" {
				d.service.Method = "https"
			} else {
				d.service.Method = "tcp"
				d.service.SNI = ""
			}
		default:
			s.prompt(d, arg)
			return
		}
		s.review(d)
	case "choice":
		d.service.Kind = arg
		if arg == "web" {
			d.service.Method = "https"
		}
		if arg == "mt" || arg == "mt-dd" {
			d.service.Method = "tcp"
			d.service.SNI = ""
		}
		s.review(d)
	case "input":
		s.input(arg)
	case "review":
		s.review(d)
	case "save", "nodeSave", "applySettings":
		s.commit(d, action)
	}
}

func splitCSV(arg string) []string {
	var values []string
	for _, v := range strings.Split(arg, ",") {
		if v = strings.TrimSpace(v); v != "" && v != "-" {
			values = append(values, v)
		}
	}
	return values
}
func (s *screen) input(arg string) {
	d := s.bot.dialogs[s.actor]
	if d == nil || d.field == "" {
		s.show("Выберите действие кнопкой ниже.", keyboard{s.nav()})
		return
	}
	field := d.field
	arg = strings.TrimSpace(arg)
	n, err := strconv.ParseInt(arg, 10, 64)
	badInput := func() { s.show("Проверьте значение. "+prompts[field], keyboard{s.nav()}) }
	if arg == "" || len(arg) > 1000 || strings.ContainsAny(arg, "\n\r\x00") {
		badInput()
		return
	}
	c := &d.service
	var text string
	switch field {
	case "name":
		c.Name = arg
		if c.Host == "" {
			s.prompt(d, "host")
			return
		}
	case "host":
		c.Host = arg
	case "sni":
		if arg == "-" {
			arg = ""
		}
		c.SNI = arg
	case "port", "schedule", "probes", "day":
		if err != nil || n < 1 || n > map[string]int64{"port": 65535, "schedule": 1440, "probes": 50, "day": 28}[field] {
			badInput()
			return
		}
		switch field {
		case "port":
			c.Port = int(n)
		case "schedule":
			c.Interval = int(n)
		case "probes":
			c.Probes = int(n)
		case "day":
			d.node.Day = int(n)
		}
	case "regions":
		c.Regions = splitCSV(arg)
		if len(c.Regions) == 0 {
			badInput()
			return
		}
	case "alias":
		d.node.Name = arg
	case "units":
		d.node.Units = splitCSV(arg)
	case "containers":
		d.node.Containers = splitCSV(arg)
	case "limitGB":
		v, e := strconv.ParseFloat(strings.ReplaceAll(arg, ",", "."), 64)
		if e != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1e9 {
			badInput()
			return
		}
		d.node.LimitGB = v
	case "register":
		text = "Зарегистрировать VPS «" + arg + "»? В личном чате появится одноразовая команда установки."
		d.changes = payload{"name": arg}
	case "grant", "revoke", "test":
		if err != nil || n <= 0 || n > 1<<52 {
			badInput()
			return
		}
		if field == "test" {
			delete(s.bot.dialogs, s.actor)
			if e := s.call("test", payload{"user": n}, nil); e != nil {
				s.failure(e)
				return
			}
			s.show("Проверка доставки выполнена.", keyboard{{s.btn("‹ Доступ", "admins", "")}, s.nav()})
			return
		}
		d.changes = payload{"user": n, "remove": field == "revoke"}
		text = fmt.Sprintf("Назначить пользователя %d администратором? Он сможет перезагружать все VPS.", n)
		if field == "revoke" {
			text = fmt.Sprintf("Отозвать права у пользователя %d и закрыть его сессии?", n)
		}
	case "allowPaid":
		if arg != "true" && arg != "false" {
			badInput()
			return
		}
		d.changes = payload{field: arg == "true"}
		text = settingsNames[field] + " · " + yes(arg == "true")
		if arg == "true" {
			text += "\nПроверки смогут использовать кредиты сверх бесплатной квоты."
		}
	case "xrayParallel", "budget", "group", "interval", "days", "detail":
		if err != nil || field == "xrayParallel" && (n < 1 || n > 4) || (field == "group" && n > 0) {
			badInput()
			return
		}
		d.changes = payload{field: n}
		text = fmt.Sprintf("%s · %d", settingsNames[field], n)
	default:
		return
	}
	if text != "" {
		s.startDialog(d)
		d.field = ""
		d.id = field
		s.show(text, keyboard{{s.btn("Подтвердить", "applySettings", ""), s.btn("Отмена", "menu", "")}})
		return
	}
	s.review(d)
}

func (s *screen) review(d *dialog) {
	d.field = ""
	s.startDialog(d)
	edit := func(title, key string) button { return s.btn(title, "field", key) }
	if n := d.node; n.ID != "" {
		text := fmt.Sprintf("%s · параметры агента\n\nСлужбы · %s\nКонтейнеры · %s\nЛимит %.2f ГиБ · начало месяца %d-го числа", n.Name, strings.Join(n.Units, ", "), strings.Join(n.Containers, ", "), n.LimitGB, n.Day)
		s.show(text, keyboard{
			{edit("Псевдоним", "alias"), edit("Службы", "units"), edit("Docker", "containers")},
			{edit("Лимит", "limitGB"), edit("День отсчёта", "day")},
			{s.btn("Сохранить", "nodeSave", ""), s.btn("Отмена", "node", n.ID)},
		})
		return
	}
	c := d.service
	valid := c.Validate()
	delta := c.Estimate()
	if d.id != "" {
		if prev := s.lookupService(d.id); prev != nil {
			delta -= prev.Estimate()
		}
	}
	body := fmt.Sprintf("%s · %s\n\nПубличные данные Globalping\n%s · %s\n%s · %d точек на регион\nИнтервал %d мин · пауза %s\n\nПубличная карточка · %s\n%s", c.Name, c.Kind, strings.ToUpper(c.Method), endpoint(c), strings.Join(c.Regions, ", "), c.Probes, c.Interval, yes(c.Paused), yes(c.Public), s.budget(delta))
	k := keyboard{
		{edit("Название", "name"), edit("Тип", "kind"), edit("Адрес", "host"), edit("Порт", "port")},
		{edit("Регионы", "regions"), edit("Интервал", "schedule"), edit("Точки", "probes")},
	}
	if c.Method == "xray" {
		body = fmt.Sprintf("%s · Xray-core · %s\nИнтервал %d мин · пауза %s", c.Name, c.Source, c.Interval, yes(c.Paused))
		k = keyboard{{s.mini("Изменить в Mini App", "#services")}}
	}
	var methods row
	if c.Method != "xray" && c.Kind != "web" && c.Kind != "mt" && c.Kind != "mt-dd" {
		methods = append(methods, edit("TCP ⇄ HTTPS", "method"))
	}
	if c.Method == "https" {
		methods = append(methods, edit("SNI", "sni"))
	}
	if len(methods) > 0 {
		k = append(k, methods)
	}
	k = append(k, row{edit("Публикация · "+yes(c.Public), "public"), edit("Пауза · "+yes(c.Paused), "paused")})
	finish := row{s.btn("Отмена", "services", "0")}
	if valid != nil {
		body += "\n\n⚠️ " + valid.Error()
	} else {
		finish = append(finish, s.btn("Сохранить", "save", ""))
	}
	s.show(body, append(k, finish))
}

func (s *screen) commit(d *dialog, action string) {
	delete(s.bot.dialogs, s.actor)
	var err error
	var body string
	var k keyboard
	stale := errors.New("карточка уже изменилась, откройте заново")
	switch action {
	case "save":
		if d.id != "" {
			c := s.lookupService(d.id)
			if c == nil || snapshot(c.Config) != d.original {
				s.failure(stale)
				return
			}
		}
		var r struct{ ID string }
		req := struct {
			ID string `json:"id"`
			checks.Config
		}{d.id, d.service}
		err = s.call("saveService", req, &r)
		body = "Сервис сохранён."
		k = keyboard{{s.btn("Открыть сервис", "service", r.ID)}}
	case "nodeSave":
		n := s.lookupNode(d.node.ID)
		if n == nil || snapshot(n.nodeSettings) != d.original {
			s.failure(stale)
			return
		}
		err = s.call("node", d.node, nil)
		body = "Настройки VPS сохранены."
		k = keyboard{{s.btn("Открыть VPS", "node", d.node.ID)}}
	case "applySettings":
		if d.changes == nil {
			s.failure(stale)
			return
		}
		switch d.id {
		case "register":
			var r struct {
				Command, Code, ID string
				Expires           int64
			}
			err = s.call("newNode", d.changes, &r)
			command := strings.TrimSuffix(r.Command, " "+r.Code)
			body = "Установка на VPS от root. Код действует до " + date(r.Expires) + ". Не передавайте его другим людям.\n\n" + command + "\n\nКод для ввода по запросу\n" + r.Code
			body += "\n\nЧтобы разрешить штатную перезагрузку VPS через агента, добавьте в конец команды --allow-reboot"
			k = keyboard{{s.btn("Открыть VPS", "node", r.ID)}}
			if len(command) > 0 && len(command) <= 256 {
				k = append(keyboard{{{Text: "Копировать команду", CopyText: map[string]string{"text": command}}, {Text: "Код", CopyText: map[string]string{"text": r.Code}}}}, k...)
			}
		case "grant", "revoke":
			err = s.call("admin", d.changes, nil)
			body = "Список администраторов обновлён."
			k = keyboard{{s.btn("Открыть доступ", "admins", "")}}
		default:
			if !configKey(d.id) {
				s.failure(stale)
				return
			}
			err = s.call("settings", d.changes, nil)
			body = "Настройки применены."
			k = keyboard{{s.btn("Настройки", "settings", "")}}
		}
	}
	if err != nil {
		s.failure(err)
		return
	}
	s.show(body, append(k, s.nav()))
}
