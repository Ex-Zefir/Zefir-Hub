package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func (f *fixture) expectLabels(labels ...string) {
	f.t.Helper()
	var got []string
	for _, row := range f.last().Markup.Keyboard {
		for _, b := range row {
			got = append(got, b.Text)
			if b.Data == "" || b.WebApp != nil || b.URL != "" || b.CopyText != nil {
				f.t.Fatalf("unexpected control in reboot menu: %+v", b)
			}
		}
	}
	if !slices.Equal(labels, got) {
		f.t.Fatalf("want buttons %q, got %q", labels, got)
	}
}

func TestRebootMenusFollowPanelOrder(t *testing.T) {
	for _, chat := range []int64{101, -1001} {
		t.Run(fmt.Sprint(chat), func(t *testing.T) {
			f := setup(t)
			groups := []nodeGroup{{ID: "service-only", Name: "Проверки"}}
			var nodes []payload
			var names, servers []string
			for i := pageSize + 1; i > 0; i-- {
				id := fmt.Sprintf("server-%02d", i)
				name := fmt.Sprintf("Группа %02d", i)
				server := fmt.Sprintf("Сервер %02d", i)
				groups = append(groups, nodeGroup{ID: fmt.Sprintf("g%d", i), Name: name, Nodes: []string{id}})
				nodes = append(nodes, payload{"id": id, "name": server})
				names = append(names, name)
				servers = append(servers, server)
			}
			snapshot, err := json.Marshal(payload{"owner": 101, "groups": groups, "nodes": nodes})
			if err != nil {
				t.Fatal(err)
			}
			f.state = string(snapshot)
			f.command(101, chat, "/reboot")
			f.expectLabels(append(names[:pageSize:pageSize], "Далее ›", "Отдельные серверы")...)
			if f.button("Отдельные серверы").Style != "primary" || f.button(names[0]).Style != "" {
				t.Fatal("only the separate-server menu entry should be highlighted")
			}
			f.choose(101, "Далее")
			f.expectLabels(names[pageSize], "‹ Назад", "Отдельные серверы")
			f.choose(101, "Отдельные серверы")
			f.expectLabels(append(servers[:pageSize:pageSize], "Далее ›", "‹ К выбору")...)
			f.choose(101, "Далее")
			f.expectLabels(servers[pageSize], "‹ Назад", "‹ К выбору")
			f.choose(101, "К выбору")
			f.expectLabels(names[pageSize], "‹ Назад", "Отдельные серверы")
			f.choose(101, "Назад")
			f.choose(101, "Отдельные серверы")
			f.choose(101, "Далее")
			f.choose(101, "Назад")
			f.expectLabels(append(servers[:pageSize:pageSize], "Далее ›", "‹ К выбору")...)
			if len(f.find("reboot")) != 0 || len(f.find("batch")) != 0 {
				t.Fatal("browsing prepared an operation")
			}
			f.choose(101, servers[0])
			if calls := f.find("reboot"); len(calls) != 1 || calls[0].data != fmt.Sprintf(`{"id":"server-%02d"}`, pageSize+1) {
				t.Fatal("wrong individual reboot target")
			}
			f.expectLabels("Перезагрузить", "Отмена")
			f.choose(101, "Отмена")
			if len(f.find("cancel")) != 1 || len(f.find("confirm")) != 0 {
				t.Fatal("cancellation was ignored")
			}
		})
	}
}

func TestRebootBatchCancelledIfPreviewUnavailable(t *testing.T) {
	for _, mode := range []string{"long", "empty", "delivery failure"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			f.state = `{"groups":[{"id":"west","name":"Запад","nodes":["a"]}]}`
			f.command(102, -1001, "/reboot")
			if mode == "delivery failure" {
				transport := f.b.http.Transport
				f.b.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
					if path.Base(r.URL.Path) == "answerCallbackQuery" {
						return transport.RoundTrip(r)
					}
					return nil, errors.New("simulated delivery failure")
				})
			} else {
				// Less than 3600 runes, but more than 3600 UTF-16 code units.
				var targets []payload
				if mode == "long" {
					for i := 0; i < 30; i++ {
						targets = append(targets, payload{"Name": strings.Repeat("🟢", 65) + strconv.Itoa(i)})
					}
				}
				dispatch := f.b.dispatch
				f.b.dispatch = func(ctx context.Context, user, chat, msg int64, action string, data json.RawMessage) (json.RawMessage, error) {
					out, err := dispatch(ctx, user, chat, msg, action, data)
					if action == "batch" && err == nil {
						return json.Marshal(payload{"ticket": "secret-ticket-batch", "plan": payload{"Name": "Запад", "Steps": targets}})
					}
					return out, err
				}
			}
			f.choose(102, "Запад")
			if calls := f.find("cancel"); len(calls) != 1 || calls[0].data != `{"ticket":"secret-ticket-batch"}` {
				t.Fatal("undeliverable confirmation left an active batch request")
			}
			for _, tkt := range f.b.actions {
				if tkt.action == "confirm" {
					t.Fatal("unsafe confirmation is still clickable")
				}
			}
		})
	}
}

func TestRebootWithoutGroups(t *testing.T) {
	for _, chat := range []int64{101, -1001} {
		f := setup(t)
		f.command(101, chat, "/reboot")
		f.expectLabels("Отдельные серверы")
		f.choose(101, "Отдельные серверы")
		f.expectLabels("Север", "‹ К выбору")
		f.choose(101, "К выбору")
		f.expectLabels("Отдельные серверы")
		f.command(101, chat, "/reboot Север")
		f.expectLabels("Перезагрузить", "Отмена")
		if calls := f.find("reboot"); len(calls) != 1 || calls[0].data != `{"id":"srv-X"}` || calls[0].message != f.last().Message {
			t.Fatal("direct /reboot by name must keep the original message")
		}
	}
	f := setup(t)
	f.state = `{"groups":[{"id":"checks","name":"Проверки","nodes":[]}]}`
	f.command(101, -1001, "/reboot")
	f.expectLabels("Отдельные серверы")
	f.choose(101, "Отдельные серверы")
	f.expectLabels("‹ К выбору")
}

func TestRebootGroupRequiresInitiatorConfirmation(t *testing.T) {
	for _, chat := range []int64{102, -1001} {
		f := setup(t)
		f.state = `{"groups":[{"ID":"west","Name":"Запад","Nodes":["a","b"]}],"nodes":[{"id":"a","name":"Осло"},{"id":"b","name":"Дублин"}]}`
		f.command(102, chat, "/reboot")
		f.expectLabels("Запад", "Отдельные серверы")
		f.choose(102, "Запад")
		f.expectLabels("Перезагрузить", "Отмена")
		confirmation := f.last()
		if calls := f.find("batch"); len(calls) != 1 || calls[0].data != `{"groups":["west"],"op":"reboot"}` ||
			calls[0].message != confirmation.Message || !strings.Contains(confirmation.Text, "Дублин (панель, последней)") {
			t.Fatalf("incorrect batch target or preview: %+v", calls)
		}
		key := f.button("Перезагрузить").Data
		f.click(101, chat, confirmation.Message, key)
		f.click(102, chat, confirmation.Message+1, key)
		if len(f.find("confirm")) != 0 {
			t.Fatal("wrong sender or message confirmed a group reboot")
		}
		f.click(102, chat, confirmation.Message, key)
		f.click(102, chat, confirmation.Message, key)
		if calls := f.find("confirm"); len(calls) != 1 || calls[0].data != `{"ticket":"secret-ticket-batch"}` ||
			calls[0].message != confirmation.Message || calls[0].chat != chat || calls[0].actor != 102 {
			t.Fatalf("wrong group confirmation: %+v", calls)
		}
	}
}
