package bot

import (
	"bytes"
	"encoding/json"
	"errors"
	"image/jpeg"
	"io"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRebootPhoto(t *testing.T) {
	for _, tc := range []struct {
		name         string
		chat, thread int64
	}{
		{"group topic", -1001, 37},
		{"private", 102, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			if _, err := jpeg.Decode(bytes.NewReader(f.photo)); err != nil {
				t.Fatalf("invalid bundled JPEG: %v", err)
			}
			m := msg(102, tc.chat, "/reboot")
			m.Thread, m.Topic = tc.thread, tc.thread != 0
			f.b.handle(t.Context(), update{Message: m})
			first := f.last()
			if len(f.writes) != 1 || first.Method != "sendPhoto" || first.Caption != "" || first.Chat != tc.chat ||
				first.Thread != tc.thread || first.Protected != (tc.chat > 0) {
				t.Fatalf("unexpected photo destination: %+v", first)
			}
			f.expectLabels("Отдельные серверы")
			for _, label := range []string{"Отдельные серверы", "Север", "Отмена"} {
				f.choose(102, label)
				got := f.last()
				if got.Method != "editMessageCaption" || got.Message != first.Message || got.Chat != first.Chat {
					t.Fatalf("%q did not edit the original photo: %+v", label, got)
				}
			}
			if len(f.writes) != 4 || len(f.find("cancel")) != 1 || len(f.find("confirm")) != 0 ||
				!strings.Contains(f.last().Caption, "отменена") {
				t.Fatal("cancellation did not finish in the original caption")
			}
		})
	}
}

func TestRebootPhotoByName(t *testing.T) {
	f := setup(t)
	f.command(102, -1001, "/reboot Север")
	f.expectLabels("Перезагрузить", "Отмена")
	if f.writes[0].Method != "sendPhoto" || f.last().Message != f.writes[0].Message ||
		!strings.Contains(f.last().Caption, "Север") {
		t.Fatal("direct reboot confirmation must use the original photo")
	}
}

func TestBannerFallback(t *testing.T) {
	t.Run("explicit refusal preserves the menu", func(t *testing.T) {
		f := setup(t)
		plain := f.b.http.Transport
		var methods []string
		var rich output
		f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
			method := path.Base(r.URL.Path)
			methods = append(methods, method)
			if method != "sendRichMessage" {
				return plain.RoundTrip(r)
			}
			if err := json.NewDecoder(r.Body).Decode(&rich); err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: http.StatusBadRequest,
				Body: io.NopCloser(strings.NewReader(`{"ok":false,"error_code":400}`))}, nil
		})
		f.command(101, 101, "/start")
		if !slices.Equal(methods, []string{"sendRichMessage", "sendMessage", "deleteMessage"}) || len(f.writes) != 1 {
			t.Fatalf("unexpected delivery attempts: %v", methods)
		}
		got := f.last()
		if len(rich.Rich.Blocks) != 2 || len(got.Rich.Blocks) != 0 || got.Text != rich.Rich.Blocks[1].Text ||
			got.Chat != rich.Chat || !got.Protected || !reflect.DeepEqual(got.Markup, rich.Markup) {
			t.Fatal("fallback changed the menu, content protection or destination")
		}
		f.choose(101, "Серверы")
		if f.last().Message != got.Message || !strings.Contains(f.last().Text, "Серверы") {
			t.Fatal("callback was not bound to the fallback message")
		}
	})

	t.Run("forbidden photos fall back to a working text menu", func(t *testing.T) {
		f := setup(t)
		plain := f.b.http.Transport
		var methods []string
		var photo output
		f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
			method := path.Base(r.URL.Path)
			methods = append(methods, method)
			if method != "sendPhoto" {
				return plain.RoundTrip(r)
			}
			photo = f.parsePhoto(r)
			return &http.Response{StatusCode: http.StatusForbidden,
				Body: io.NopCloser(strings.NewReader(`{"ok":false,"error_code":403}`))}, nil
		})
		m := msg(102, -1001, "/reboot")
		m.Thread, m.Topic = 37, true
		f.b.handle(t.Context(), update{Message: m})
		if !slices.Equal(methods, []string{"sendPhoto", "sendMessage", "deleteMessage"}) || len(f.writes) != 1 {
			t.Fatalf("unexpected delivery attempts: %v", methods)
		}
		got := f.last()
		if got.Caption != "" || photo.Caption != "" || got.Text != "Перезагрузка VPS" || got.Chat != m.Chat.ID || got.Thread != m.Thread ||
			len(got.Rich.Blocks) != 0 || !reflect.DeepEqual(got.Markup, photo.Markup) {
			t.Fatal("text fallback lost the topic, caption or keyboard")
		}
		for _, label := range []string{"Отдельные серверы", "Север", "Отмена"} {
			f.choose(102, label)
			p := f.last()
			if p.Method != "editMessageText" || p.Message != got.Message || p.Caption != "" || len(p.Rich.Blocks) != 0 {
				t.Fatalf("expected plain edits for the fallback message, got %+v", p)
			}
		}
		if len(f.find("cancel")) != 1 {
			t.Fatal("fallback keyboard did not cancel the reboot")
		}
	})

	t.Run("uncertain delivery is never retried", func(t *testing.T) {
		f := setup(t)
		var methods []string
		f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
			methods = append(methods, path.Base(r.URL.Path))
			return nil, errors.New("connection lost after sending the request")
		})
		f.command(102, -1001, "/reboot")
		if !slices.Equal(methods, []string{"sendPhoto", "deleteMessage"}) || len(f.b.actions) != 0 {
			t.Fatalf("network failure retried or left active buttons: %v", methods)
		}
	})
}
