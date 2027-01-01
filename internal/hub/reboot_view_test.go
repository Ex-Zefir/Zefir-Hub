package hub

import (
	"strings"
	"testing"
)

func TestMinimalBatchReboot(t *testing.T) {
	l := newLife(t)
	l.allow()
	b := &batch{Op: "reboot", Name: "VPN", Chat: fixtureGroup, Message: 45, User: fixtureAdmin, Started: 100, Steps: []step{
		{Name: "🇩🇪 Германия", State: "ok"},
		{Name: "🇪🇪 Эстония", State: "running"},
		{Name: "🇳🇱 Нидерланды", State: "queued", Panel: true},
	}}
	l.h.d.Batch = b
	l.h.d.Machines["ee"] = &machine{Job: &job{Chat: b.Chat, Message: b.Message, User: b.User}}
	check := func(s string) {
		t.Helper()
		last := -1
		for _, v := range b.Steps {
			idx := strings.Index(s, v.Name)
			if idx <= last || strings.Count(s, v.Name) != 1 {
				t.Fatal(s)
			}
			last = idx
		}
	}
	for _, ts := range []int64{104, 108} {
		f := l.h.rebootFrames(ts)
		if len(f) != 1 || f[0].id != 45 || !f[0].transient {
			t.Fatal(f)
		}
		check(f[0].text)
		c := f[0].card
		if c == nil || c.Done || c.Group != "VPN" || c.Elapsed != ts-100 || len(c.Rows) != 3 || c.Rows[2].Name != "🇳🇱 Нидерланды (панель)" || c.Rows[1].State != "running" {
			t.Fatal(c)
		}
		if !strings.Contains(f[0].text, rebootFrame(ts)+" 🇪🇪") || strings.Contains(f[0].text, "Все в сети") {
			t.Fatal(f)
		}
	}
	if b.rebootText(104) == b.rebootText(108) {
		t.Fatal("no animation")
	}
	b.Done = true
	b.Steps[1].State = "failed"
	b.Steps[2].State = "skipped"
	result := b.rebootText(202)
	check(result)
	if !strings.Contains(result, "❌ 🇪🇪") || !strings.Contains(result, "⏸️ 🇳🇱") || strings.Contains(result, "Все в сети") {
		t.Fatal(result)
	}
	u := b.telegramUpdate(202, result)
	b.Steps[1].State = "ok"
	if u.transient || u.card == nil || !u.card.Done || u.card.Rows[1].State != "failed" || u.card.Rows[2].State != "skipped" {
		t.Fatal(u.card)
	}
	b.Steps[2].State = "ok"
	result = b.rebootText(202)
	check(result)
	if !strings.Contains(result, "Все в сети · 1 мин 42 с") || strings.Count(result, "✅") != 3 {
		t.Fatal(result)
	}
}
func TestMinimalSingleReboot(t *testing.T) {
	m := &machine{Job: &job{Accepted: 100, Phase: "boot"}}
	m.Name = "🇪🇪 Эстония"
	for phase, state := range map[string]string{"": "running", bootOK: "ok", "Нет ответа": "failed"} {
		c := singleRebootUpdate(m, 128, phase).card
		if c == nil || c.Done != (phase != "") || c.Rows[0].State != state || c.Elapsed != 28 || c.Rows[0].Name != m.Name {
			t.Fatal(c)
		}
	}
	if s := singleRebootText(m, 128, ""); !strings.Contains(s, "Проверяю службы · 28 с") || strings.Contains(s, "✅") {
		t.Fatal(s)
	}
	if s := singleRebootText(m, 134, bootOK); s != "✅ 🇪🇪 Эстония\nВ сети · 34 с" {
		t.Fatal(s)
	}
	if s := singleRebootText(m, 700, "Нет ответа"); !strings.Contains(s, "⚠️") || strings.Contains(s, "✅") {
		t.Fatal(s)
	}
}
