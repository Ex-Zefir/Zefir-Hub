package bot

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMiniAppData(t *testing.T) {
	const token = "12345:mock"
	now := time.Unix(1800000000, 0)
	auth := strconv.FormatInt(now.Unix(), 10)
	userJSON := `{"id":99999999999,"first_name":"Тест","username":"someone"}`
	key := hmac.New(sha256.New, []byte("WebAppData"))
	key.Write([]byte(token))
	digest := hmac.New(sha256.New, key.Sum(nil))
	fmt.Fprintf(digest, "auth_date=%s\nquery_id=q\nsignature=abc\nuser=%s", auth, userJSON)
	query := "user=" + url.QueryEscape(userJSON) + "&query_id=q&auth_date=" + auth + "&signature=abc&hash=" + hex.EncodeToString(digest.Sum(nil))
	if got, err := VerifyInitData(token, query, now); got != 99999999999 || err != nil {
		t.Fatalf("valid InitData: %d %v", got, err)
	}
	for _, bad := range []string{"", query + "&auth_date=1", query + "&hash=00", query + "&user=other", strings.Replace(query, "99999999999", "123", 1), query + "&unexpected=1"} {
		if _, err := VerifyInitData(token, bad, now); err == nil {
			t.Fatal("invalid InitData accepted")
		}
	}
	for _, badTime := range []time.Time{now.Add(301 * time.Second), now.Add(-31 * time.Second)} {
		if _, err := VerifyInitData(token, query, badTime); err == nil {
			t.Fatal("invalid date accepted")
		}
	}
	if _, err := VerifyInitData("", query, now); err == nil {
		t.Fatal("missing token")
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
func response(result string) *http.Response {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":` + result + "}"))}
}

type output struct {
	Method string `json:"-"`
	Rich   struct {
		Blocks []struct {
			Type, Text string
			Photo      struct{ Type, Media string }
		}
	} `json:"rich_message"`
	Chat      int64  `json:"chat_id"`
	Message   int64  `json:"message_id"`
	Thread    int64  `json:"message_thread_id"`
	Caption   string `json:"caption"`
	Text      string `json:"text"`
	Protected bool   `json:"protect_content"`
	Markup    struct {
		Keyboard keyboard `json:"inline_keyboard"`
	} `json:"reply_markup"`
}
type recorded struct {
	actor, chat, message int64
	action               string
	data                 string
}
type fixture struct {
	t       *testing.T
	photo   []byte
	state   string
	b       *Bot
	actions []recorded
	writes  []output
	counter int64
	revoked bool
	deleted int
}

func (f *fixture) parsePhoto(r *http.Request) output {
	f.t.Helper()
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		f.t.Fatal(err)
	}
	defer r.MultipartForm.RemoveAll()
	file, header, err := r.FormFile("photo")
	if err != nil {
		f.t.Fatal(err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil || len(r.MultipartForm.File["photo"]) != 1 || header.Header.Get("Content-Type") != "image/jpeg" ||
		!bytes.Equal(data, f.photo) {
		f.t.Fatalf("expected the original JPEG in the photo part: %v", err)
	}
	var p output
	if p.Chat, err = strconv.ParseInt(r.FormValue("chat_id"), 10, 64); err != nil {
		f.t.Fatal(err)
	}
	if thread := r.FormValue("message_thread_id"); thread != "" {
		if p.Thread, err = strconv.ParseInt(thread, 10, 64); err != nil {
			f.t.Fatal(err)
		}
	}
	if protect := r.FormValue("protect_content"); protect != "" {
		if p.Protected, err = strconv.ParseBool(protect); err != nil {
			f.t.Fatal(err)
		}
	}
	p.Caption = r.FormValue("caption")
	if keys := r.FormValue("reply_markup"); keys != "" {
		if err = json.Unmarshal([]byte(keys), &p.Markup); err != nil {
			f.t.Fatal(err)
		}
	}
	return p
}

const testState = `{
    "owner":101, "user":101, "version":"v1.0", "admins":[102],
    "settings":{"group":-1001,"interval":30,"budget":480,"days":30,"detail":120},
    "alerts":[{"at":1,"text":"Потеря связи"}],
    "contacts":{"101":"доставлено"},
    "nodes":[{"id":"srv-X","name":"Север","report":{"hostname":"private.example","cpu":11,"allowReboot":true,"lossPct":0.1},"last":12,"day":1,"history":[{"cpu":50,"ram":34,"rx":1,"tx":2,"at":12}]}],
    "services":[{"id":"target-Y","name":"Тест","host":"test.example.net","kind":"web","method":"https","port":443,"regions":["RU"],"probes":3,"interval":20,"results":[{"state":"up","ok":3,"total":3,"ms":42}]}],
    "release":{"latest":"v2.0","previous":["v0.9"]}
}`

func setup(t *testing.T) *fixture {
	photo, err := os.ReadFile("../hub/web/tg-reboot.jpg")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, counter: 400, state: testState, photo: photo}
	f.b = New("mock:token", "https://hub.example", photo, func(_ context.Context, a, c, m int64, action string, data json.RawMessage) (json.RawMessage, error) {
		f.actions = append(f.actions, recorded{a, c, m, action, string(data)})
		if f.revoked || (a != 101 && a != 102) || (c < 0 && c != -1001) {
			return nil, errors.New("нет доступа")
		}
		switch action {
		case "state":
			return json.RawMessage(f.state), nil
		case "updateAgent":
			return json.RawMessage(`{"status":"Проверяем подпись"}`), nil
		case "reboot":
			return json.RawMessage(`{"ticket":"secret-ticket","expires":123456}`), nil
		case "batch":
			return json.RawMessage(`{"ticket":"secret-ticket-batch","plan":{"Name":"Запад","Steps":[{"Name":"Осло"},{"Name":"Дублин","Panel":true}],"Width":1,"Continue":false}}`), nil
		case "login":
			return json.RawMessage(`{"url":"https://hub.example/#login=private-code"}`), nil
		case "newNode":
			return json.RawMessage(`{"id":"new","code":"private-code","command":"bash /root/install.sh private-code"}`), nil
		case "saveService":
			return json.RawMessage(`{"id":"new-target"}`), nil
		default:
			return json.RawMessage("{}"), nil
		}
	})
	f.b.username = "MyTestBot"
	f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.Host != "api.telegram.org" {
			t.Fatal("bad target")
		}
		method := path.Base(r.URL.Path)
		switch method {
		case "deleteMessage":
			f.deleted++
			return response("true"), nil
		case "answerCallbackQuery":
			return response("true"), nil
		case "sendMessage", "sendRichMessage", "editMessageText", "sendPhoto", "editMessageCaption":
			var p output
			if method == "sendPhoto" {
				p = f.parsePhoto(r)
			} else if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				t.Fatal(err)
			}
			p.Method = method
			if method == "sendPhoto" || method == "editMessageCaption" {
				if p.Text != "" || p.Caption == "" {
					t.Fatal("expected a non-empty photo caption instead of message text")
				}
				p.Text = p.Caption
			}
			if blocks := p.Rich.Blocks; len(blocks) > 0 {
				if len(blocks) != 2 || blocks[0].Type != "photo" || blocks[0].Photo.Type != "photo" || blocks[1].Type != "paragraph" || p.Text != "" || !strings.HasPrefix(blocks[0].Photo.Media, "https://hub.example/tg-") {
					t.Fatal("invalid branded menu")
				}
				p.Text = blocks[1].Text
			}
			if p.Message == 0 {
				f.counter++
				p.Message = f.counter
			}
			f.writes = append(f.writes, p)
			for _, r := range p.Markup.Keyboard {
				for _, btn := range r {
					if len(btn.Data) > 64 || strings.Contains(btn.Data, "secret-ticket") {
						t.Fatalf("invalid callback_data %q", btn.Data)
					}
					if p.Chat < 0 && (btn.WebApp != nil || btn.URL != "" || btn.CopyText != nil) {
						t.Fatal("private button leaked to group")
					}
				}
			}
			return response(fmt.Sprintf(`{"message_id":%d}`, p.Message)), nil
		default:
			t.Fatalf("unexpected method %s", r.URL.Path)
		}
		return nil, errors.New("unexpected method")
	})
	return f
}

func TestAgentUpdate(t *testing.T) {
	const update = `"agent":{"available":true,"method":"https","target":"v0.3.0"},"report":{"version":"v0.2.0",`
	current := strings.Replace(testState, `"report":{`, update, 1)
	f := setup(t)
	f.state = current
	f.command(101, 101, "/node Север")
	if !strings.Contains(f.last().Text, "v0.2.0") || !strings.Contains(f.last().Text, "v0.3.0") {
		t.Fatal("missing installed or target version")
	}
	f.choose(101, "Обновить агента")
	confirm := f.button("Установить v0.3.0")
	p := f.last()
	f.click(102, 101, p.Message, confirm.Data)
	f.click(101, -1001, p.Message, confirm.Data)
	f.click(101, 101, p.Message+1, confirm.Data)
	if len(f.find("updateAgent")) != 0 {
		t.Fatal("agent update ran without private owner confirmation")
	}
	f.choose(101, "Отмена")
	f.click(101, 101, p.Message, confirm.Data)
	if len(f.find("updateAgent")) != 0 {
		t.Fatal("cancelled confirmation accepted")
	}
	f.choose(101, "Обновить агента")
	f.state = strings.Replace(current, "v0.3.0", "v0.4.0", 1)
	f.choose(101, "Установить v0.3.0")
	if len(f.find("updateAgent")) != 0 {
		t.Fatal("changed target accepted")
	}
	f.choose(101, "Открыть карточку")
	f.choose(101, "Обновить агента")
	p = f.last()
	confirm = f.button("Установить v0.4.0")
	f.click(101, 101, p.Message, confirm.Data)
	f.click(101, 101, p.Message, confirm.Data)
	calls := f.find("updateAgent")
	if len(calls) != 1 || calls[0].actor != 101 || calls[0].chat != 101 || calls[0].data != `{"id":"srv-X","version":"v0.4.0"}` ||
		!strings.Contains(f.last().Text, "Проверяем подпись") {
		t.Fatalf("unexpected update %v or response %s", calls, f.last().Text)
	}
}

func TestAgentUpdateAccessAndSSH(t *testing.T) {
	f := setup(t)
	f.state = strings.Replace(testState, `"report":{`, `"agent":{"available":true,"method":"ssh","target":"v0.2.0"},"report":{"version":"v0.1.0",`, 1)
	f.command(101, 101, "/node Север")
	legacy := f.button("Обновить через SSH")
	if legacy.WebApp["url"] != "https://hub.example/#nodes" || legacy.Data != "" {
		t.Fatal("SSH should only be available in the private Mini App")
	}
	for _, mode := range []string{"ssh", "https"} {
		f.state = strings.Replace(strings.Replace(f.state, `"method":"ssh"`, `"method":"`+mode+`"`, 1), "v0.1.0", "v0.1.1", 1)
		f.command(102, 102, "/node Север")
		for _, row := range f.last().Markup.Keyboard {
			for _, b := range row {
				if strings.Contains(b.Text, "Обновить агент") || b.WebApp != nil {
					t.Fatal("agent update visible to admin")
				}
			}
		}
	}
	f.command(101, -1001, "/updateAgent Север")
	f.command(101, 101, "/confirmAgent Север")
	f.state = strings.Replace(f.state, `"available":true`, `"busy":true,"message":"Сборка передана"`, 1)
	f.command(101, 101, "/node Север")
	if !strings.Contains(f.last().Text, "Сборка передана") || len(f.find("updateAgent")) != 0 {
		t.Fatal("unexpected action or missing progress")
	}
}

func msg(a, c int64, text string) *message {
	m := &message{ID: 3, Date: time.Now().Unix(), From: user{ID: a}, Text: text}
	m.Chat.ID = c
	m.Chat.Type = "private"
	if c < 0 {
		m.Chat.Type = "supergroup"
	}
	return m
}
func (f *fixture) command(a, c int64, text string) {
	f.b.handle(f.t.Context(), update{Message: msg(a, c, text)})
}
func (f *fixture) last() output {
	f.t.Helper()
	if len(f.writes) == 0 {
		f.t.Fatal("no response")
	}
	return f.writes[len(f.writes)-1]
}
func (f *fixture) button(label string) button {
	f.t.Helper()
	for _, row := range f.last().Markup.Keyboard {
		for _, btn := range row {
			if strings.Contains(btn.Text, label) {
				return btn
			}
		}
	}
	f.t.Fatalf("missing button %s in %v", label, f.last())
	return button{}
}
func (f *fixture) click(a, c, id int64, data string) {
	m := msg(a, c, "")
	m.ID = id
	f.b.handle(f.t.Context(), update{Callback: &callback{ID: "fake", From: user{ID: a}, Message: m, Data: data}})
}
func (f *fixture) choose(a int64, label string) {
	f.t.Helper()
	p := f.last()
	f.click(a, p.Chat, p.Message, f.button(label).Data)
}
func (f *fixture) find(name string) []recorded {
	var found []recorded
	for _, a := range f.actions {
		if a.action == name {
			found = append(found, a)
		}
	}
	return found
}

func TestGroupGuardAndReplay(t *testing.T) {
	f := setup(t)
	for _, text := range []string{"/login", "/admin", "/reboot@OtherBot", "/confirm secret-ticket", "/settings", "/grant 444", "/ssh", "/import", "/start"} {
		f.command(101, -1001, text)
	}
	for _, k := range []string{"sender", "via", "forward", "bot", "old"} {
		m := msg(101, -1001, "/reboot Север")
		switch k {
		case "sender":
			m.Sender = json.RawMessage("{}")
		case "via":
			m.Via = json.RawMessage("{}")
		case "forward":
			m.Forward = json.RawMessage("{}")
		case "bot":
			m.From.Bot = true
		case "old":
			m.Date -= 200
		}
		f.b.handle(t.Context(), update{Message: m})
	}
	if len(f.actions) != 0 {
		t.Fatal("unsafe command reached dispatcher")
	}
	f.command(999, -1001, "/reboot")
	f.command(101, -4004, "/reboot")
	if len(f.writes) > 0 {
		t.Fatal("revealed information to unauthorized sender")
	}
	f.command(102, -1001, "/reboot@MyTestBot")
	f.choose(102, "Отдельные серверы")
	f.choose(102, "Север")
	p := f.last()
	if !strings.Contains(p.Text, "60 секунд") || !strings.Contains(p.Text, "102") || strings.Contains(p.Text, "private.example") {
		t.Fatal(p.Text)
	}
	key := f.button("Перезагрузить").Data
	f.click(101, p.Chat, p.Message, key)
	f.click(102, -4004, p.Message, key)
	f.click(102, p.Chat, p.Message+1, key)
	f.click(102, p.Chat, p.Message, "confirm")
	if len(f.find("confirm")) != 0 {
		t.Fatal("incorrect sender, chat or message accepted")
	}
	f.click(102, p.Chat, p.Message, key)
	f.click(102, p.Chat, p.Message, key)
	confirm := f.find("confirm")
	req := f.find("reboot")
	if len(confirm) != 1 || len(req) != 1 || req[0].message != confirm[0].message || confirm[0].message != p.Message || confirm[0].chat != p.Chat || confirm[0].actor != 102 || !strings.Contains(confirm[0].data, "secret-ticket") {
		t.Fatalf("bad confirmation %#v", f.actions)
	}
}
func TestRevokeBeforeClick(t *testing.T) {
	f := setup(t)
	f.command(102, -1001, "/reboot Север")
	f.revoked = true
	f.choose(102, "Перезагрузить")
	if len(f.find("confirm")) != 0 {
		t.Fatal("revoked action accepted")
	}
}
func TestPrivateFormsAndSecrets(t *testing.T) {
	f := setup(t)
	f.command(101, 101, "/start")
	if f.button("Mini App").WebApp["url"] != "https://hub.example/" || !f.last().Protected {
		t.Fatalf("%v", f.last())
	}
	f.choose(101, "Вход в браузере")
	if !strings.Contains(f.button("Войти").URL, "#login=") {
		t.Fatal("missing login")
	}
	f.command(101, 101, "/ssh")
	if f.button("Установка агента").WebApp["url"] != "https://hub.example/#nodes" {
		t.Fatal("wrong SSH target")
	}
	f.command(101, 101, "/import")
	if f.button("Импорт").WebApp["url"] != "https://hub.example/#services" {
		t.Fatal("wrong import target")
	}
	f.command(101, 101, "/add")
	f.command(101, 101, "Москва")
	f.command(101, 101, "vless://DO-NOT-LOG@host")
	if f.deleted != 1 || strings.Contains(f.last().Text, "DO-NOT-LOG") {
		t.Fatal("secret handling")
	}
	f.command(101, 101, "service.example.net")
	f.choose(101, "Тип")
	f.choose(101, "web")
	f.choose(101, "Регионы")
	f.command(101, 101, "RU,DE")
	if !strings.Contains(f.last().Text, "Globalping") {
		t.Fatal("no preview")
	}
	f.choose(101, "Сохранить")
	saved := f.find("saveService")
	if len(saved) != 1 || !strings.Contains(saved[0].data, `"regions":["RU","DE"]`) || !strings.Contains(saved[0].data, `"method":"https"`) {
		t.Fatalf("%#v", saved)
	}
	f.command(101, 101, "/register")
	f.command(101, 101, "VPS1")
	f.choose(101, "Подтвердить")
	if strings.Contains(f.button("Копировать команду").CopyText["text"], "private-code") {
		t.Fatal("token in command history")
	}
	f.command(101, 101, "/editnode Север")
	f.choose(101, "Службы")
	f.command(101, 101, "nginx.service")
	f.choose(101, "Сохранить")
	if result := f.find("node"); len(result) != 1 || !strings.Contains(result[0].data, "nginx.service") {
		t.Fatal(result)
	}
}
func TestOwnerActions(t *testing.T) {
	f := setup(t)
	for _, cmd := range []string{"/grant 999", "/set budget 500", "/group -4004", "/rollback v0.9", "/update", "/ssh"} {
		f.command(102, 102, cmd)
	}
	for _, a := range f.actions {
		if a.action != "state" {
			t.Fatalf("owner operation by admin: %+v", a)
		}
	}
	f.command(101, 101, "/grant 999")
	old := f.last()
	stale := f.button("Подтвердить").Data
	f.command(101, 101, "/group -4004")
	f.click(101, 101, old.Message, stale)
	if len(f.find("admin")) > 0 || len(f.find("settings")) > 0 {
		t.Fatal("stale confirmation applied")
	}
	f.choose(101, "Подтвердить")
	if got := f.find("settings"); len(got) != 1 || got[0].data != `{"group":-4004}` {
		t.Fatal(got)
	}
	f.command(101, 101, "/grant 999")
	f.choose(101, "Подтвердить")
	if len(f.find("admin")) != 1 {
		t.Fatal(f.actions)
	}
	f.command(101, 101, "/rollback v0.9")
	f.choose(101, "Откатить")
	if len(f.find("rollback")) != 1 {
		t.Fatal(f.actions)
	}
	f.command(101, 101, "/chatid@MyTestBot")
	f.command(101, -1004, "/chatid@MyTestBot")
	if f.last().Chat != 101 || !strings.Contains(f.last().Text, "-1004") {
		t.Fatal("wrong group ID bootstrap")
	}
}
func TestDashboardAndRecovery(t *testing.T) {
	f := setup(t)
	owner := int64(101)
	run := func(command string) { f.command(owner, owner, command) }
	click := func(label string) { f.choose(owner, label) }
	expect := func(part string) {
		t.Helper()
		if !strings.Contains(f.last().Text, part) {
			t.Fatalf("expected %q in %s", part, f.last().Text)
		}
	}
	run("/start")
	click("Инциденты")
	expect("Потеря связи")
	click("В меню")
	click("Журнал")
	expect("пока нет")
	run("/services")
	click("Тест")
	expect("42 мс")
	click("История")
	expect("замеры")
	click("‹ Сервис")
	click("Проверить сеть")
	expect("Запрошена")
	click("Показать результат")
	click("Приостановить")
	expect("пауза да")
	click("Сохранить")
	if got := f.find("saveService"); len(got) != 1 || !strings.Contains(got[0].data, `"paused":true`) {
		t.Fatal(got)
	}
	run("/delete Тест")
	expect("Удалить сервис")
	click("Удалить")
	expect("удалён")
	run("/vps")
	click("Север")
	expect("11.0%")
	click("Графики")
	expect("история")
	click("‹ Сервер")
	click("Перезагрузить")
	click("Отмена")
	expect("отменена")
	if len(f.find("cancel")) != 1 || len(f.find("confirm")) != 0 {
		t.Fatal(f.actions)
	}
	run("/deletenode Север")
	click("Удалить")
	expect("удалён")
	run("/settings")
	click("Детализация")
	run("60")
	click("Подтвердить")
	expect("применены")
	run("/settings")
	click("Кредиты")
	click("Запретить")
	click("Подтвердить")
	expect("применены")
	run("/admins")
	click("Тест · 101")
	expect("выполнена")
	run("/admins")
	click("Отозвать")
	expect("102")
	click("Подтвердить")
	expect("обновлён")
	run("/versions")
	click("Проверить GitHub")
	click("Обновить до")
	click("Обновить")
	expect("v2.0")
	if len(f.find("update")) != 1 || len(f.find("test")) != 1 || len(f.find("settings")) != 2 {
		t.Fatal(f.actions)
	}
	if err := f.b.Notify(t.Context(), -1001, "private"); err == nil {
		t.Fatal("group accepted private alert")
	}
	if err := f.b.Notify(t.Context(), owner, "private"); err != nil {
		t.Fatal(err)
	}
	click("Открыть сводку")
	expect("инциденты")
	if err := f.b.Edit(t.Context(), -1001, 44, "VPS готов"); err != nil {
		t.Fatal(err)
	}
	if f.last().Message != 44 || f.last().Chat != -1001 || len(f.last().Markup.Keyboard) > 0 {
		t.Fatal(f.last())
	}
}
func TestPollAndTransportPrivacy(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var offsets []int64
	other := f.b.http.Transport
	f.b.username = ""
	f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		switch path.Base(r.URL.Path) {
		case "getMe":
			return response(`{"username":"MyTestBot","is_bot":true,"id":888}`), nil
		case "setMyCommands":
			return response("true"), nil
		case "getUpdates":
			var p struct{ Offset int64 }
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				t.Fatal(err)
			}
			offsets = append(offsets, p.Offset)
			if len(offsets) > 1 {
				cancel()
				return response("[]"), nil
			}
			return response(fmt.Sprintf(`[{"update_id":1000,"message":{"message_id":21,"date":%d,"text":"/start","chat":{"id":101,"type":"private"},"from":{"id":101}}}]`, time.Now().Unix())), nil
		}
		return other.RoundTrip(r)
	})
	f.b.Run(ctx)
	if !slices.Equal(offsets, []int64{0, 1001}) || len(f.find("state")) != 1 {
		t.Fatal(offsets, f.actions)
	}
	f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) { return nil, errors.New(r.URL.String()) })
	if err := f.b.Notify(t.Context(), 101, "test"); err == nil || strings.Contains(err.Error(), f.b.token) {
		t.Fatal("credential leaked in error")
	}
}
