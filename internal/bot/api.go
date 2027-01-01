// Package bot is the Telegram user interface of Zefir Hub. It does not keep a
// separate role database. Even a click on an old button goes to the dispatcher.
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
	"log"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

type Dispatcher func(ctx context.Context, userID, chatID, messageID int64, action string, data json.RawMessage) (json.RawMessage, error)

type Bot struct {
	cleanup     cleanupQueue
	token       string
	panel       string
	rebootPhoto []byte
	http        *http.Client
	dispatch    Dispatcher
	// Only accessed on the single polling goroutine.
	username string
	dialogs  map[int64]*dialog
	actions  map[string]ticket
}

func New(token, publicURL string, rebootPhoto []byte, dispatch Dispatcher) *Bot {
	return &Bot{
		token: token, panel: strings.TrimRight(publicURL, "/"), dispatch: dispatch,
		rebootPhoto: rebootPhoto,
		http:        &http.Client{Timeout: 40 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		dialogs:     map[int64]*dialog{}, actions: map[string]ticket{},
	}
}

// VerifyInitData verifies the signed Telegram Mini App query. The caller must
// still check that the authenticated user currently has access to the panel.
func VerifyInitData(token, raw string, now time.Time) (int64, error) {
	invalid := errors.New("не удалось подтвердить вход через Telegram")
	if token == "" || len(raw) > 16384 {
		return 0, invalid
	}
	q, err := url.ParseQuery(raw)
	if err != nil || len(q["hash"]) != 1 {
		return 0, invalid
	}
	supplied, err := hex.DecodeString(q.Get("hash"))
	if err != nil || len(supplied) != sha256.Size {
		return 0, invalid
	}
	q.Del("hash")
	lines := make([]string, 0, len(q))
	for k, v := range q {
		if k == "" || len(v) != 1 || strings.ContainsAny(k, "=\r\n") || strings.ContainsAny(v[0], "\r\n") {
			return 0, invalid
		}
		lines = append(lines, k+"="+v[0])
	}
	sort.Strings(lines)
	key := hmac.New(sha256.New, []byte("WebAppData"))
	key.Write([]byte(token))
	mac := hmac.New(sha256.New, key.Sum(nil))
	mac.Write([]byte(strings.Join(lines, "\n")))
	if !hmac.Equal(mac.Sum(nil), supplied) {
		return 0, invalid
	}
	stamp, err := strconv.ParseInt(q.Get("auth_date"), 10, 64)
	if err != nil || stamp < now.Unix()-300 || stamp > now.Unix()+30 {
		return 0, invalid
	}
	var u user
	if json.Unmarshal([]byte(q.Get("user")), &u) != nil || u.ID < 1 || u.Bot {
		return 0, invalid
	}
	return u.ID, nil
}

type user struct {
	ID       int64  `json:"id"`
	Bot      bool   `json:"is_bot"`
	Username string `json:"username"`
	First    string `json:"first_name"`
	Last     string `json:"last_name"`
}
type message struct {
	ID   int64 `json:"message_id"`
	Date int64 `json:"date"`
	From user  `json:"from"`
	Chat struct {
		ID    int64  `json:"id"`
		Type  string `json:"type"`
		Title string `json:"title"`
	} `json:"chat"`
	Sender  json.RawMessage `json:"sender_chat"`
	Forward json.RawMessage `json:"forward_origin"`
	Via     json.RawMessage `json:"via_bot"`
	Thread  int64           `json:"message_thread_id"`
	Topic   bool            `json:"is_topic_message"`
	Text    string          `json:"text"`
}
type callback struct {
	ID      string   `json:"id"`
	From    user     `json:"from"`
	Message *message `json:"message"`
	Data    string   `json:"data"`
}
type update struct {
	ID       int64     `json:"update_id"`
	Message  *message  `json:"message"`
	Callback *callback `json:"callback_query"`
}
type button struct {
	Text     string            `json:"text"`
	Data     string            `json:"callback_data,omitempty"`
	URL      string            `json:"url,omitempty"`
	WebApp   map[string]string `json:"web_app,omitempty"`
	CopyText map[string]string `json:"copy_text,omitempty"`
	Style    string            `json:"style,omitempty"`
}
type row []button
type keyboard []row
type payload map[string]any
type command struct {
	Name        string `json:"command"`
	Description string `json:"description"`
}

var errUnchanged = errors.New("сообщение уже обновлено")

type apiError struct{ code, retry int }

func RetryAfter(err error) time.Duration {
	var e *apiError
	if errors.As(err, &e) && e.retry > 0 {
		return time.Duration(e.retry) * time.Second
	}
	return 0
}

func (e *apiError) Error() string { return fmt.Sprintf("Telegram API, код %d", e.code) }

func (b *Bot) call(ctx context.Context, method string, data any, result any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return errors.New("не удалось подготовить сообщение")
	}
	return b.request(ctx, method, "application/json", raw, result)
}

// Never return raw HTTP errors: the URL embeds the bot credential.
func (b *Bot) request(ctx context.Context, method, contentType string, raw []byte, result any) error {
	if b.token == "" {
		return errors.New("Telegram не настроен")
	}
	if method != "getUpdates" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.telegram.org/bot"+b.token+"/"+method, bytes.NewReader(raw))
	if err != nil {
		return errors.New("проверьте токен Telegram")
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := b.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("нет соединения с Telegram")
	}
	defer resp.Body.Close()
	var env struct {
		Description string          `json:"description"`
		OK          bool            `json:"ok"`
		Code        int             `json:"error_code"`
		Result      json.RawMessage `json:"result"`
		Parameters  struct {
			Retry int `json:"retry_after"`
		} `json:"parameters"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&env) != nil {
		return &apiError{resp.StatusCode, 0}
	}
	if !env.OK || resp.StatusCode != http.StatusOK {
		if env.Code == 0 {
			env.Code = resp.StatusCode
		}
		if (method == "editMessageText" || method == "editMessageCaption" || method == "editMessageMedia") && env.Code == 400 && strings.Contains(env.Description, "message is not modified") {
			return errUnchanged
		}
		return &apiError{env.Code, env.Parameters.Retry}
	}
	if result != nil && json.Unmarshal(env.Result, result) != nil {
		return errors.New("неполный ответ Telegram")
	}
	return nil
}

func clampText(s string, n int) string {
	// Telegram counts some text limits in UTF-16 code units.
	left := n
	for i, c := range s {
		left--
		if c > 0xffff {
			left--
		}
		if left <= 0 {
			return s[:i] + "…"
		}
	}
	return s
}

func (b *Bot) show(ctx context.Context, chatID, messageID, thread int64, text string, keys keyboard, art string) (int64, error) {
	p := payload{"chat_id": chatID, "text": clampText(text, 4050), "link_preview_options": payload{"is_disabled": true}}
	if keys == nil {
		keys = keyboard{}
	}
	p["reply_markup"] = payload{"inline_keyboard": keys}
	method := "sendMessage"
	if messageID > 0 {
		method = "editMessageText"
		p["message_id"] = messageID
	} else {
		if chatID > 0 {
			p["protect_content"] = true
		}
		if thread > 0 {
			p["message_thread_id"] = thread
		}
	}
	var sent message
	// Rich overview messages can switch back to regular text on navigation.
	if art != "" && strings.HasPrefix(b.panel, "https://") {
		rich := maps.Clone(p)
		delete(rich, "text")
		delete(rich, "link_preview_options")
		rich["rich_message"] = payload{"blocks": []payload{
			{"type": "photo", "photo": payload{"type": "photo", "media": b.panel + "/" + art}},
			{"type": "paragraph", "text": p["text"]},
		}}
		m := method
		if messageID == 0 {
			m = "sendRichMessage"
		}
		err := b.call(ctx, m, rich, &sent)
		if err == nil {
			return sent.ID, nil
		}
		// A definite refusal can occur in text-only groups or on older Bot API
		// servers. Never send twice when delivery is uncertain.
		if !mediaRefused(err) {
			return 0, err
		}
	}
	if first, _, ok := strings.Cut(p["text"].(string), "\n"); ok && len(first) > 0 && len(first) < 180 {
		p["entities"] = []payload{{"type": "bold", "offset": 0, "length": len(utf16.Encode([]rune(first)))}}
	}
	err := b.call(ctx, method, p, &sent)
	return sent.ID, err
}

func (b *Bot) Send(ctx context.Context, chatID int64, text string) (int64, error) {
	id, err := b.show(ctx, chatID, 0, 0, text, nil, "")
	if err == nil {
		b.ExpireReply(chatID, id)
	}
	return id, err
}
func (b *Bot) Edit(ctx context.Context, chatID, messageID int64, text string) error {
	if messageID <= 0 {
		return errors.New("нужен идентификатор сообщения")
	}
	// Progress can outlive the bot process. The persisted message ID can also
	// point to a text-only menu (older versions, restricted chats, long plans).
	if fitsCaption(text) {
		_, err := b.caption(ctx, chatID, messageID, text, nil)
		if errors.Is(err, errUnchanged) {
			return nil
		}
		var refusal *apiError
		if !errors.As(err, &refusal) || refusal.code != http.StatusBadRequest {
			return err
		}
	}
	_, err := b.show(ctx, chatID, messageID, 0, text, nil, "")
	if errors.Is(err, errUnchanged) {
		return nil
	}
	return err
}
func (b *Bot) Notify(ctx context.Context, chatID int64, text string) error {
	if chatID <= 0 {
		return errors.New("нужен личный чат Telegram")
	}
	_, err := b.show(ctx, chatID, 0, 0, text, keyboard{{{Text: "Открыть сводку", Data: "menu"}}}, "")
	return err
}

func pause(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// Run polls serially. Only the server dispatcher decides what the sender can
// do. No webhook gets deleted implicitly, even on a Telegram conflict.
func (b *Bot) Run(ctx context.Context) {
	if b.token == "" || b.dispatch == nil {
		return
	}
	go b.cleanupLoop(ctx)
	var offset int64
	delay := time.Second
	for ctx.Err() == nil {
		if b.username == "" {
			var u user
			if err := b.call(ctx, "getMe", payload{}, &u); err != nil || u.Username == "" {
				if ctx.Err() == nil {
					log.Printf("telegram getMe: %v", err)
				}
				pause(ctx, 30*time.Second)
				continue
			}
			b.username = u.Username
			for scope, list := range commands {
				if err := b.call(ctx, "setMyCommands", payload{"commands": list, "scope": payload{"type": scope}}, nil); err != nil {
					log.Printf("telegram setMyCommands: %v", err)
				}
			}
		}
		var events []update
		err := b.call(ctx, "getUpdates", payload{"offset": offset, "timeout": 25, "limit": 30, "allowed_updates": []string{"message", "callback_query"}}, &events)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("telegram getUpdates: %v", err)
			wait := delay
			var api *apiError
			if errors.As(err, &api) && api.retry > 0 {
				wait = max(wait, time.Duration(api.retry)*time.Second)
			}
			pause(ctx, wait)
			delay = min(delay*2, 60*time.Second)
			continue
		}
		delay = time.Second
		b.expire()
		for _, ev := range events {
			if ctx.Err() != nil {
				return
			}
			if ev.ID < offset {
				continue
			}
			b.handle(ctx, ev)
			offset = ev.ID + 1
		}
	}
}
