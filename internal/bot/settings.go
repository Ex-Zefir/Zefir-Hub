package bot

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

func (s *screen) settings() {
	a := s.data.Settings
	title := fmt.Sprintf("Настройки\n\nОтчёты каждые %d с\nГрафики с шагом %d с\nХранение %d дн.\n\n%s\nПлатные кредиты · %s", a.Interval, a.Detail, a.Days, s.budget(0), yes(a.AllowPaid))
	title += fmt.Sprintf("\nXray-core · одновременно до %d проверок", max(1, a.XrayParallel))
	if q := s.data.Quota; q.At > 0 {
		if q.Credits >= 0 {
			title += fmt.Sprintf(" · %d", q.Credits)
		}
		title += "\nСнимок квоты · " + date(q.At)
		if q.Reset > 0 {
			title += "\nОбновление лимита · " + date(q.Reset)
		}
	}
	key := func(label, field string) button { return s.btn(label, "configure", field) }
	k := keyboard{{key("Отчёты", "interval"), key("Детализация", "detail"), key("Хранение", "days")}}
	if s.owner() {
		k = append(k, row{key("Бюджет", "budget"), key("Кредиты", "allowPaid"), key("Xray-core", "xrayParallel")})
	}
	s.show(title, append(k, row{s.btn("Доступ и уведомления", "admins", "")}, s.nav()))
}

func (s *screen) admins() {
	role := "Администратор"
	if s.owner() {
		role = "Владелец"
	}
	body := fmt.Sprintf("%s · ID %d\n\nВладелец назначает администраторов. Каждый из них может перезагружать все VPS. Права в самой группе доступа не дают.\n\n", role, s.actor)
	if s.data.Settings.Group < 0 {
		body += fmt.Sprintf("Разрешённый чат · %d", s.data.Settings.Group)
	} else {
		body += "Управление из группы отключено."
	}
	if s.owner() && s.bot.username != "" {
		body += "\nЧтобы узнать ID новой группы, отправьте в ней /chatid@" + s.bot.username + ". Ответ придёт в личные сообщения."
	}
	body += "\n\nДоставка оповещений"
	k := keyboard{}
	ids := []int64{s.actor}
	if s.owner() {
		ids = append(ids, s.data.Admins...)
	}
	for i, id := range ids {
		state := s.data.Contacts[id]
		if state == "" {
			state = "не проверено"
		}
		idString := strconv.FormatInt(id, 10)
		body += "\n" + idString + " · " + state
		if i >= 24 {
			continue
		}
		r := row{s.btn("Тест · "+idString, "test", idString)}
		if id != s.data.Owner {
			r = append(r, s.btn("Отозвать", "askRevoke", idString))
		}
		k = append(k, r)
	}
	if len(ids) > 24 {
		body += "\nДля остальных используйте /test или /revoke с ID."
	}
	if s.owner() {
		k = append(k, row{s.btn("Назначить", "configure", "grant"), s.btn("Изменить группу", "configure", "group")})
	}
	s.show(body, append(k, s.nav()))
}

func (s *screen) versions(refresh bool) {
	if refresh {
		if err := s.call("versions", nil, nil); err != nil {
			s.failure(err)
			return
		}
		var updated state
		if err := s.call("state", nil, &updated); err != nil {
			s.failure(err)
			return
		}
		s.data = updated
	}
	r := s.data.Release
	text := "Zefir Hub · " + s.data.Version + "\nПроверка релизов · " + date(r.Checked)
	if r.Latest != "" {
		text += "\nСтабильная версия · " + r.Latest
	}
	if r.Status != "" {
		text += "\n" + clampText(r.Status, 240)
	}
	if len(r.Previous) > 0 {
		text += "\nСохранены · " + strings.Join(r.Previous, ", ")
	}
	if r.Info != "" {
		text += "\n\n" + clampText(r.Info, 2400)
	}
	k := keyboard{{s.btn("Проверить GitHub Releases", "refresh", "")}}
	if s.owner() {
		if r.Latest != "" && s.data.Version != r.Latest && (r.Available == nil || *r.Available) {
			k = append(k, row{s.btn("Обновить до "+r.Latest, "update", r.Latest)})
		}
		for _, v := range r.Previous {
			k = append(k, row{s.btn("Вернуть "+v, "rollback", v)})
		}
	}
	s.show(text, append(k, s.nav()))
}

func (s *screen) validRelease(action, version string) bool {
	if !s.owner() || version == "" || version == s.data.Version {
		return false
	}
	switch action {
	case "update":
		return version == s.data.Release.Latest
	case "rollback":
		return slices.Contains(s.data.Release.Previous, version)
	}
	return false
}
func (s *screen) releaseAction(action, version string) {
	if !s.validRelease(action, version) {
		s.versions(false)
		return
	}
	title := "Обновить"
	if action == "rollback" {
		title = "Откатить"
	}
	s.show(fmt.Sprintf("%s панель с %s до %s?\n\nУправление временно прервётся. Убедитесь, что резервная копия доступна.", title, s.data.Version, version), keyboard{
		{s.btn(title, "executeUpdate", action+" "+version), s.btn("Отмена", "versions", "")},
	})
}
func (s *screen) executeUpdate(arg string) {
	action, version, _ := strings.Cut(arg, " ")
	if !s.validRelease(action, version) {
		s.failure(errors.New("обновите список версий"))
		return
	}
	if err := s.call(action, payload{"version": version}, nil); err != nil {
		s.failure(err)
		return
	}
	s.show("Запрошена установка "+version+". После запуска проверьте результат командой /versions.", nil)
}
