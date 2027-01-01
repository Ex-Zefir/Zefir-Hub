package hub

import (
	"strings"
	"testing"
	"zefir/internal/agent"
)

func TestGroupResume(t *testing.T) {
	l := newLife(t)
	l.allow()
	a := l.connected(true)
	b := l.enroll("Control", true)
	r := agent.Report{ID: b.ID, BootID: "panelA", AllowReboot: true, MemTotal: 100, MemAvail: 80}
	l.post(agent.ReportPath, r, b.Token, 200)
	l.h.hostBoot = "panelA"
	l.call(fixtureOwner, 0, "order", M{"kind": "nodes", "order": []string{b.ID, a.ID}})
	l.reject(fixtureAdmin, 0, "collection", M{"name": "bad"})
	l.call(fixtureOwner, 0, "collection", M{"name": "Fleet", "nodes": []string{b.ID, a.ID}, "width": 1})
	l.reject(fixtureOwner, 0, "collection", M{"name": "Second", "nodes": []string{a.ID}})
	l.call(fixtureOwner, 0, "collection", M{"name": "Second", "nodes": []string{a.ID}, "overlap": true})
	gs := l.h.d.Groups
	p := readLife[struct{ Ticket string }](t, l.call(fixtureAdmin, fixtureGroup, "batch", M{"op": "reboot", "groups": []string{gs[0].ID, gs[1].ID}}))
	l.reject(fixtureOwner, fixtureGroup, "confirm", M{"ticket": p.Ticket})
	l.call(fixtureAdmin, fixtureGroup, "confirm", M{"ticket": p.Ticket})
	if len(l.h.d.Batch.Steps) != 2 || l.h.d.Machines[b.ID].Job != nil {
		t.Fatal("panel not last")
	}
	poll := func(n agent.EnrollResponse, boot string) *agent.Reboot {
		return readLife[agent.Directive](t, l.post(agent.PollPath, agent.PollRequest{ID: n.ID, BootID: boot}, n.Token, 200).Body.Bytes()).Reboot
	}
	if poll(a, "bootA") == nil {
		t.Fatal("missing directive")
	}
	l.post(agent.ReportPath, agent.Report{ID: a.ID, BootID: "bootB", AllowReboot: true, MemTotal: 100, MemAvail: 80}, a.Token, 200)
	l.h.tick(now())
	if poll(b, "panelA") == nil {
		t.Fatal("missing panel reboot")
	}
	r.BootID = "panelB"
	l.post(agent.ReportPath, r, b.Token, 200)
	l.h.tick(now())
	if l.h.d.Batch.Done {
		t.Fatal("unverified local reboot")
	}
	l.restart()
	l.h.hostBoot = "panelB"
	if poll(b, "panelB") != nil {
		t.Fatal("replayed")
	}
	l.post(agent.ReportPath, r, b.Token, 200)
	l.h.tick(now())
	if !l.h.d.Batch.Done || l.h.d.Batch.Steps[1].State != "ok" {
		t.Fatalf("%+v", l.h.d.Batch)
	}
}
func TestControlRole(t *testing.T) {
	l := newLife(t)
	l.allow()
	n := l.connected(false)
	m := l.h.d.Machines[n.ID]
	m.Report.Control = true
	m.Units = []string{"example.service"}
	data := M{"op": "stop", "targets": []binding{{n.ID, "systemd:example.service"}}}
	l.reject(fixtureAdmin, 0, "batch", data)
	l.reject(fixtureOwner, fixtureGroup, "batch", data)
	p := readLife[struct{ Ticket string }](t, l.call(fixtureOwner, 0, "batch", data))
	l.call(fixtureOwner, 0, "confirm", M{"ticket": p.Ticket})
	d := readLife[agent.Directive](t, l.post(agent.PollPath, agent.PollRequest{ID: n.ID, BootID: "bootA"}, n.Token, 200).Body.Bytes())
	if d.Control == nil || d.Control.Op != "stop" || d.Reboot != nil {
		t.Fatal("wrong directive")
	}
	m.Report.ControlID = d.Control.ID
	m.Report.ControlOK = true
	m.Report.Services = []agent.Service{{Kind: "systemd", Name: "example.service", State: "stopped"}}
	l.post(agent.ReportPath, m.Report, n.Token, 200)
	l.h.tick(now())
	if !l.h.d.Batch.Done || l.h.d.Batch.Steps[0].State != "ok" {
		t.Fatal(l.h.d.Batch)
	}
}
func TestRebootPause(t *testing.T) {
	l := newLife(t)
	l.allow()
	a := l.connected(true)
	n := l.h.d.Machines[a.ID]
	l.h.hostBoot = "other"
	n.Cool = now() + 180
	p := readLife[struct {
		Ticket string
		Plan   batch
	}](t, l.call(fixtureAdmin, fixtureGroup, "batch", M{"op": "reboot", "nodes": []string{a.ID}}))
	if p.Plan.Steps[0].Pause <= 0 {
		t.Fatal("missing pause in confirmation")
	}
	l.call(fixtureAdmin, fixtureGroup, "confirm", M{"ticket": p.Ticket})
	b := l.h.d.Batch
	if !strings.Contains(b.Status, "ошибок 0 · пропущено 1") {
		t.Fatal(b.Status)
	}
	if !b.Done || n.Job != nil || b.Steps[0].State != "cooldown" || strings.Contains(b.Status, "с ошибками") || !strings.Contains(b.rebootText(now()), "пропущен, пауза") {
		t.Fatal(b)
	}
	other := l.enroll("South", true)
	l.post(agent.ReportPath, agent.Report{ID: other.ID, BootID: "bootB", AllowReboot: true, MemTotal: 100, MemAvail: 80}, other.Token, 200)
	ts := now()
	l.h.d.Batch = &batch{Op: "reboot", User: fixtureOwner, Created: ts, Width: 1, Steps: []step{{Node: a.ID, Boot: "bootA", State: "queued"}, {Node: other.ID, Boot: "bootB", State: "queued"}}}
	l.h.advance(ts)
	if l.h.d.Batch.Steps[0].State != "cooldown" || n.Job != nil || l.h.d.Machines[other.ID].Job == nil {
		t.Fatal("pause stopped the next server")
	}
	n.Cool = ts
	l.h.d.Batch = &batch{Op: "reboot", User: fixtureOwner, Created: ts, Steps: []step{{Node: a.ID, Boot: "bootA", State: "queued", Pause: 1}}}
	l.h.advance(ts)
	if n.Job == nil || l.h.d.Batch.Steps[0].State != "running" {
		t.Fatal("expired pause blocked reboot")
	}
}
func TestGroupFailure(t *testing.T) {
	for _, proceed := range []bool{false, true} {
		l := newLife(t)
		a := l.connected(true)
		l.h.d.Batch = &batch{Op: "reboot", User: fixtureOwner, Created: now(), Continue: proceed, Width: 1, Steps: []step{{State: "failed"}, {Node: a.ID, Boot: "bootA", State: "queued"}}}
		l.h.advance(now())
		if (l.h.d.Machines[a.ID].Job != nil) != proceed {
			t.Fatal("incorrect failure policy")
		}
	}
}
