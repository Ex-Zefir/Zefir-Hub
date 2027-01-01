package bot

import (
	"context"
	"fmt"
	"html"
	"log"
	"strings"
	"time"
)

type originKey struct{}
type origin struct {
	from  user
	title string
	mini  bool
}

func MiniAppContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, originKey{}, origin{mini: true})
}

func displayName(s string) string { return html.EscapeString(strings.Join(strings.Fields(s), " ")) }

// NotifyReboot snapshots only trusted Telegram metadata before the request
// ends. Network calls run independently of the dispatch lock and HTTP request.
func (b *Bot) NotifyReboot(run, request context.Context, owner, actor, chat int64, target string, started int64) {
	if owner <= 0 || actor <= 0 || actor == owner || b.token == "" {
		return
	}
	src, _ := request.Value(originKey{}).(origin)
	go func() {
		err := b.sendRebootNotice(run, src, owner, actor, chat, target, started)
		if err != nil && run.Err() == nil {
			log.Printf("telegram reboot notice: %v", err)
		}
	}()
}

func (b *Bot) sendRebootNotice(ctx context.Context, src origin, owner, actor, chat int64, target string, started int64) error {
	who := src.from
	if who.ID != actor || chat == 0 {
		who = user{ID: actor}
		var profile user
		lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := b.call(lookup, "getChat", payload{"chat_id": actor}, &profile)
		cancel()
		if err == nil && profile.ID == actor {
			who = profile
		}
	}
	name := "@" + displayName(who.Username)
	if who.Username == "" {
		label := displayName(who.First + " " + who.Last)
		if label == "" {
			label = "Профиль"
		}
		name = fmt.Sprintf(`<a href="tg://user?id=%d">%s</a> · ID %d`, actor, label, actor)
	}
	source := "Личные сообщения"
	switch {
	case chat < 0:
		source = displayName(src.title)
		if source == "" {
			source = fmt.Sprintf("Группа %d", chat)
		}
	case chat == 0 && src.mini:
		source = "Mini App"
	case chat == 0:
		source = "Веб-панель"
	}
	stamp := time.Unix(started, 0).In(time.FixedZone("МСК", 3*3600)).Format("02.01.2006 · 15:04:05")
	text := fmt.Sprintf("🔄 <b>Запущена перезагрузка</b>\n\n👤 %s\n🕐 %s МСК\n%s\n💬 %s", name, stamp, displayName(target), source)
	data := payload{"chat_id": owner, "text": text, "parse_mode": "HTML", "protect_content": true, "link_preview_options": payload{"is_disabled": true}}
	err := b.call(ctx, "sendMessage", data, nil)
	if d := RetryAfter(err); d > 0 {
		pause(ctx, d)
		if ctx.Err() == nil {
			return b.call(ctx, "sendMessage", data, nil)
		}
	}
	return err
}
