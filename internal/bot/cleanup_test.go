package bot

import (
	"context"
	"encoding/json"
	bolt "go.etcd.io/bbolt"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCommandLifetime(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	db, err := bolt.Open(filepath.Join(t.TempDir(), "state.db"), 0600, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = f.b.RestoreCleanup(db); err != nil {
		t.Fatal(err)
	}
	var removed []replyID
	next := f.b.http.Transport
	f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if path.Base(r.URL.Path) == "deleteMessage" {
			var p output
			if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
				t.Fatal(err)
			}
			removed = append(removed, replyID{p.Chat, p.Message})
			return response("true"), nil
		}
		return next.RoundTrip(r)
	})
	f.command(102, -1001, "/reboot@OtherBot")
	f.command(102, -1001, "/status")
	f.command(102, -9999, "/reboot")
	f.command(102, -1001, "/reboot@MyTestBot")
	f.choose(102, "Отдельные серверы")
	f.b.deleteExpired(ctx, time.Now().Add(time.Hour))
	if len(removed) != 1 || removed[0] != (replyID{-1001, 3}) || len(f.b.cleanup.deadlines) != 0 {
		t.Fatal(removed)
	}
	start := time.Now()
	f.command(101, 101, "/start")
	k := replyID{101, f.last().Message}
	if len(removed) != 2 || removed[1] != (replyID{101, 3}) || f.b.cleanup.deadlines[k] < start.Add(5*time.Minute).UnixMilli() {
		t.Fatal(removed)
	}
	f.b.cleanup.deadlines[k] = start.UnixMilli()
	f.choose(101, "Серверы")
	at := f.b.cleanup.deadlines[k]
	if at < start.Add(5*time.Minute).UnixMilli() {
		t.Fatal("timer did not reset")
	}
	if err = f.b.Notify(ctx, 101, "Инцидент"); err != nil {
		t.Fatal(err)
	}
	restarted := setup(t)
	if err = restarted.b.RestoreCleanup(db); err != nil {
		t.Fatal(err)
	}
	if len(restarted.b.cleanup.deadlines) != 1 || restarted.b.cleanup.deadlines[k] != at {
		t.Fatal("timer not restored")
	}
	restarted.b.http.Transport = f.b.http.Transport
	restarted.b.deleteExpired(ctx, time.UnixMilli(at-1))
	if len(removed) != 2 {
		t.Fatal("premature deletion")
	}
	restarted.b.deleteExpired(ctx, time.UnixMilli(at))
	if len(removed) != 3 || removed[2] != k {
		t.Fatal(removed)
	}
}

func TestActiveRebootLifetime(t *testing.T) {
	f := setup(t)
	f.command(101, 101, "/reboot Север")
	id := f.last().Message
	f.choose(101, "Перезагрузить")
	f.b.deleteExpired(t.Context(), time.Now().Add(time.Hour))
	if f.deleted != 1 || len(f.b.cleanup.deadlines) != 0 {
		t.Fatal("active status expired")
	}
	f.b.ExpireReply(101, id)
	f.b.deleteExpired(t.Context(), time.Now().Add(6*time.Minute))
	if f.deleted != 2 {
		t.Fatal("final status not removed")
	}
}

func TestRebootNoticeRecipient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := setup(t)
		ctx := t.Context()
		f.b.NotifyReboot(ctx, ctx, 101, 101, 101, "Север", 1)
		synctest.Wait()
		if len(f.writes) != 0 {
			t.Fatal("owner received own notice")
		}
		next := f.b.dispatch
		f.b.dispatch = func(ctx context.Context, user, chat, msg int64, action string, data json.RawMessage) (json.RawMessage, error) {
			if action == "confirm" {
				f.b.NotifyReboot(t.Context(), ctx, 101, user, chat, "Север", 1)
			}
			return next(ctx, user, chat, msg, action, data)
		}
		f.command(102, -1001, "/reboot Север")
		m := msg(102, -1001, "")
		m.ID = f.last().Message
		m.Chat.Title = "Группа"
		cb := callback{ID: "test", From: user{ID: 102, Username: "operator"}, Message: m, Data: f.button("Перезагрузить").Data}
		f.b.handle(ctx, update{Callback: &cb})
		synctest.Wait()
		if p := f.last(); p.Chat != 101 || !strings.Contains(p.Text, "@operator") || !strings.Contains(p.Text, "Группа") {
			t.Fatal(p)
		}
	})
}
func TestRebootNotice(t *testing.T) {
	f := setup(t)
	next := f.b.http.Transport
	f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if path.Base(r.URL.Path) == "getChat" {
			return response(`{"id":102,"first_name":"Alex <B>"}`), nil
		}
		return next.RoundTrip(r)
	})
	src := origin{from: user{ID: 102, Username: "operator"}, title: "Support & Ops"}
	for _, c := range []struct {
		chat       int64
		src        origin
		who, where string
	}{
		{-1001, src, "@operator", "Support &amp; Ops"},
		{102, src, "@operator", "Личные сообщения"},
		{0, origin{mini: true}, "Alex &lt;B&gt;", "Mini App"},
		{0, origin{}, "tg://user?id=102", "Веб-панель"},
	} {
		if err := f.b.sendRebootNotice(t.Context(), c.src, 101, 102, c.chat, "VPN <test>", 0); err != nil {
			t.Fatal(err)
		}
		p := f.last()
		if p.Chat != 101 || !p.Protected || len(f.b.cleanup.deadlines) != 0 {
			t.Fatal(p)
		}
		for _, s := range []string{c.who, c.where, "VPN &lt;test&gt;", "01.01.1970 · 03:00:00 МСК"} {
			if !strings.Contains(p.Text, s) {
				t.Fatal(p.Text)
			}
		}
	}
}
