package hub

import (
	"strings"
	"testing"
	"zefir/internal/checks"
)

func TestXrayPermissions(t *testing.T) {
	l := newLife(t)
	l.allow()
	if l.h.d.Settings.XrayParallel != 1 {
		t.Fatal("default concurrency")
	}
	l.reject(fixtureAdmin, 0, "settings", M{"xrayParallel": 2})
	l.reject(fixtureOwner, 0, "settings", M{"xrayParallel": 0})
	l.reject(fixtureOwner, 0, "settings", M{"xrayParallel": 5})
	l.call(fixtureOwner, 0, "settings", M{"xrayParallel": 3})
	l.reject(fixtureAdmin, 0, "xraySources", nil)
	l.reject(fixtureOwner, fixtureGroup, "xraySources", nil)
	l.reject(fixtureAdmin, 0, "saveService", M{"method": " XRAY "})
	l.reject(fixtureOwner, 0, "addMany", M{"items": []M{{"method": "xray"}}})
	c := checks.Config{Name: "VPS", Host: "edge.example.org", SNI: "www.example.org", Kind: "vless", Method: "xray", Source: "3x-ui", Outbound: "private-tag", Public: true}
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
	l.h.services["item"] = &checks.Service{ID: "item", Config: c}
	l.h.persist("item")
	l.restart()
	if l.h.d.Settings.XrayParallel != 3 {
		t.Fatal("concurrency not persisted")
	}
	if !strings.Contains(string(l.h.snapshot(fixtureOwner)), "private-tag") || strings.Contains(string(l.h.snapshot(fixtureAdmin)), "private-tag") || strings.Contains(string(l.h.public()), "private-tag") {
		t.Fatal("tag visibility")
	}
	l.reject(fixtureAdmin, 0, "deleteService", M{"id": "item"})
	l.reject(fixtureAdmin, 0, "saveService", M{"id": "item", "name": "a", "host": "test.example.org", "kind": "vless", "method": "tcp"})
	l.call(fixtureOwner, 0, "saveService", M{"id": "item", "name": "a", "host": "test.example.org", "kind": "vless", "method": "tcp"})
	if l.h.services["item"].Outbound != "" {
		t.Fatal("stale tag")
	}
}
