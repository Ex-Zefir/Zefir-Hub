package hub

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"zefir/internal/agent"
)

func upgradeFixture(t *testing.T, corrupt bool) (*life, agent.EnrollResponse, agent.Report) {
	l := newLife(t)
	pub, sk, _ := ed25519.GenerateKey(rand.Reader)
	l.cfg.Repo = "example/test"
	l.cfg.PublicKey = base64.StdEncoding.EncodeToString(pub)
	l.cfg.Version = "v0.2.0"
	l.restart()
	l.allow()
	en := l.connected(true)
	r := agent.Report{ID: en.ID, Arch: "arm64", Version: "v0.1.9", BootID: "bootA", CanUpdate: true, AllowReboot: true}
	l.post(agent.ReportPath, r, en.Token, 200)
	payload := "mock-program"
	sig := ed25519.Sign(sk, []byte(fmt.Sprintf("zefir-agent-linux-arm64\nv0.2.0\n%x", sha256.Sum256([]byte(payload)))))
	if corrupt {
		sig[0] ^= 0x01
	}
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = assetTransport(func(req *http.Request) (*http.Response, error) {
		b := payload
		expected := "https://github.com/example/test/releases/download/v0.2.0/zefir-agent-linux-arm64"
		switch req.URL.String() {
		case expected + ".sig":
			b = string(sig)
		case expected:
		default:
			return nil, fmt.Errorf("unexpected file")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(b))}, nil
	})
	return l, en, r
}
func waitUpgrade(t *testing.T, l *life, id string) upgradeJob {
	t.Helper()
	until := time.Now().Add(4 * time.Second)
	for time.Now().Before(until) {
		l.h.mu.Lock()
		j := *l.h.d.Machines[id].Upgrade
		l.h.mu.Unlock()
		if j.Phase != "preparing" {
			return j
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("upgrade not prepared")
	return upgradeJob{}
}
func TestAgentUpdateLifecycle(t *testing.T) {
	l, en, r := upgradeFixture(t, false)
	in := M{"id": en.ID, "version": "v0.2.0"}
	l.reject(fixtureAdmin, 0, "updateAgent", in)
	l.reject(fixtureOwner, fixtureGroup, "updateAgent", in)
	l.reject(fixtureOwner, 0, "updateAgent", M{"id": en.ID, "version": "v9.0.0"})
	l.call(fixtureOwner, 0, "updateAgent", in)
	j := waitUpgrade(t, l, en.ID)
	if j.Phase != "queued" {
		t.Fatal(j.Message)
	}
	l.reject(fixtureOwner, 0, "updateAgent", in)
	l.reject(fixtureOwner, 0, "reboot", in)
	l.reject(fixtureAdmin, 0, "deleteNode", in)
	l.restart()
	d := readLife[agent.Directive](t, l.post(agent.PollPath, agent.PollRequest{ID: en.ID, BootID: r.BootID}, en.Token, 200).Body.Bytes())
	if d.Update == nil || d.Update.ID != j.ID || d.Update.Version != j.Version || d.Update.Signature == "" || d.Reboot != nil {
		t.Fatal("missing or malformed update")
	}
	fetch := func(id, key string, status int) string {
		req := httptest.NewRequest("GET", l.cfg.URL+"/api/agent/update/"+id, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		return l.request(req, status).Body.String()
	}
	fetch(j.ID, l.enroll("Other", false).Token, 403)
	fetch("wrong", en.Token, 403)
	if fetch(j.ID, en.Token, 200) != "mock-program" {
		t.Fatal("incorrect asset")
	}
	fetch(j.ID, en.Token, 403)
	l.post(agent.ReportPath, r, en.Token, 200)
	if !busyAgent(l.h.d.Machines[en.ID]) {
		t.Fatal("early success")
	}
	r.UpdateID = j.ID
	r.Version = j.Version
	l.post(agent.ReportPath, r, en.Token, 200)
	l.restart()
	m := l.h.d.Machines[en.ID]
	if m.Upgrade.Phase != "done" || busyAgent(m) || l.h.agentView(m).Available || m.Token != hash(en.Token) || !m.Report.AllowReboot || len(m.History) == 0 {
		t.Fatal("bad result")
	}
	l.reject(fixtureOwner, 0, "updateAgent", in)
}
func TestAgentUpdateFailures(t *testing.T) {
	for _, scenario := range []string{"corrupt", "timeout", "rollback", "offline", "legacy"} {
		t.Run(scenario, func(t *testing.T) {
			l, en, r := upgradeFixture(t, scenario == "corrupt")
			m := l.h.d.Machines[en.ID]
			in := M{"id": en.ID, "version": "v0.2.0"}
			if scenario == "offline" {
				m.Last -= 86400
				l.reject(fixtureOwner, 0, "updateAgent", in)
				return
			}
			if scenario == "legacy" {
				m.Report.Version = "v0.1.0"
				m.Report.CanUpdate = false
				if l.h.agentView(m).Method != "ssh" {
					t.Fatal("legacy upgrade missing")
				}
				l.reject(fixtureOwner, fixtureOwner, "updateAgent", in)
				l.reject(fixtureOwner, 0, "updateAgent", in)
				return
			}
			l.call(fixtureOwner, fixtureOwner, "updateAgent", in)
			j := waitUpgrade(t, l, en.ID)
			switch scenario {
			case "timeout":
				// Keep the daily hub release check outside this test. Otherwise
				// its background request can outlive the fixture's database.
				l.h.d.Release.Checked = j.Expires + 1
				l.h.tick(j.Expires + 1)
			case "rollback":
				r.UpdateID = j.ID
				r.UpdateError = "failure"
				l.post(agent.ReportPath, r, en.Token, 200)
			}
			if m.Upgrade.Phase != "failed" || busyAgent(m) {
				t.Fatal("missing failure", m.Upgrade)
			}
			d := readLife[agent.Directive](t, l.post(agent.ReportPath, r, en.Token, 200).Body.Bytes())
			if d.Update != nil {
				t.Fatal("failed job reissued")
			}
		})
	}
}
