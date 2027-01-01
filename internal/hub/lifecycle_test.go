package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	bolt "go.etcd.io/bbolt"

	"zefir/internal/agent"
	"zefir/internal/checks"
)

const (
	fixtureOwner   int64 = 5120055011
	fixtureAdmin   int64 = 4440077700
	fixtureGroup   int64 = -1001234500019
	fixtureMessage int64 = 71
)

// No listener, scheduler, agent or bot is started. Tests issue requests directly
// to the actual handler and inspect commands as data, never executing them.
type life struct {
	t   *testing.T
	cfg Config
	h   *Hub
	mux http.Handler
}

func newLife(t *testing.T) *life {
	t.Helper()
	l := &life{t: t, cfg: Config{URL: "https://control.example.org", Data: t.TempDir(), Owner: fixtureOwner, Version: "test"}}
	l.restart()
	t.Cleanup(func() {
		if l.h != nil {
			if err := l.h.db.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	return l
}
func (l *life) restart() {
	l.t.Helper()
	if l.h != nil {
		if err := l.h.db.Close(); err != nil {
			l.t.Fatal(err)
		}
		l.h = nil
	}
	h, err := open(context.Background(), l.cfg)
	if err != nil {
		l.t.Fatal(err)
	}
	l.h = h
	l.mux = h.routes()
}
func (l *life) call(who, chat int64, action string, payload M) json.RawMessage {
	l.t.Helper()
	result, err := l.h.dispatch(context.Background(), who, chat, fixtureMessage, action, bytesOf(payload))
	if err != nil {
		l.t.Fatalf("%s failed: %v", action, err)
	}
	return result
}
func (l *life) reject(who, chat int64, action string, payload M) {
	l.t.Helper()
	if _, err := l.h.dispatch(context.Background(), who, chat, fixtureMessage, action, bytesOf(payload)); err == nil {
		l.t.Fatalf("%s accepted unexpectedly", action)
	}
}
func (l *life) allow() {
	l.call(fixtureOwner, 0, "admin", M{"user": fixtureAdmin})
	l.call(fixtureOwner, 0, "settings", M{"group": fixtureGroup})
}
func (l *life) request(req *http.Request, status int) *httptest.ResponseRecorder {
	l.t.Helper()
	w := httptest.NewRecorder()
	l.mux.ServeHTTP(w, req)
	if w.Code != status {
		l.t.Fatalf("%s %s: got status %d, want %d", req.Method, req.URL.Path, w.Code, status)
	}
	return w
}
func (l *life) post(path string, payload any, credentials any, status int) *httptest.ResponseRecorder {
	l.t.Helper()
	req := httptest.NewRequest(http.MethodPost, l.cfg.URL+path, bytes.NewReader(bytesOf(payload)))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if !strings.HasPrefix(path, "/api/agent/") {
		req.Header.Set("Origin", l.cfg.URL)
		req.Header.Set("X-Zefir", "1")
	}
	switch a := credentials.(type) {
	case *http.Cookie:
		req.AddCookie(a)
	case string:
		req.Header.Set("Authorization", "Bearer "+a)
	}
	return l.request(req, status)
}
func readLife[T any](t *testing.T, data []byte) T {
	t.Helper()
	var x T
	if err := json.Unmarshal(data, &x); err != nil {
		t.Fatal(err)
	}
	return x
}
func (l *life) link(user int64) string {
	l.t.Helper()
	v := readLife[struct{ URL string }](l.t, l.call(user, user, "login", M{}))
	value, ok := strings.CutPrefix(v.URL, l.cfg.URL+"/#login=")
	if !ok || len(value) < 32 {
		l.t.Fatal("login code missing or exposed outside the fragment")
	}
	return value
}
func (l *life) login(code string) *http.Cookie {
	l.t.Helper()
	w := l.post("/api/auth", M{"code": code}, nil, http.StatusOK)
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "hub_session" || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].Path != "/" || cookies[0].SameSite != http.SameSiteLaxMode {
		l.t.Fatal("unsafe browser session")
	}
	return cookies[0]
}

func TestHubAuthAndOrigin(t *testing.T) {
	l := newLife(t)
	l.allow()
	l.reject(fixtureAdmin, fixtureGroup, "login", M{})
	l.reject(fixtureAdmin, fixtureOwner, "login", M{})
	l.reject(77, 77, "login", M{})
	l.reject(fixtureAdmin, 0, "login", M{})
	code := l.link(fixtureAdmin)
	// Link previews only fetch the page and cannot consume the fragment.
	preview := httptest.NewRequest("GET", l.cfg.URL+"/", nil)
	w := httptest.NewRecorder()
	l.mux.ServeHTTP(w, preview)
	if len(w.Result().Cookies()) > 0 || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("unsafe link preview")
	}
	for _, headers := range [][2]string{{"", "1"}, {"https://other.example.org", "1"}, {l.cfg.URL, ""}, {l.cfg.URL + ".example", "1"}} {
		req := httptest.NewRequest("POST", l.cfg.URL+"/api/auth", bytes.NewReader(bytesOf(M{"code": code})))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", headers[0])
		req.Header.Set("X-Zefir", headers[1])
		l.request(req, 403)
	}
	l.post("/api/auth", M{"demo": true}, nil, 400)
	l.post("/api/auth", M{"initData": "unverified"}, nil, 400)
	sessionCookie := l.login(code)
	l.post("/api/auth", M{"code": code}, nil, 400)
	l.post("/api/action/state", M{}, nil, 401)
	s := l.post("/api/action/state", M{}, sessionCookie, 200)
	if readLife[struct{ User int64 }](t, s.Body.Bytes()).User != fixtureAdmin {
		t.Fatal("wrong session identity")
	}
	l.post("/api/action/admin", M{"user": 500}, sessionCookie, 403)
	req := httptest.NewRequest("POST", l.cfg.URL+"/api/action/state", strings.NewReader("{}"))
	req.AddCookie(sessionCookie)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Zefir", "1")
	req.Header.Set("Origin", "https://unrelated.example.org")
	l.request(req, 403)
	l.post("/api/action/logout", M{}, sessionCookie, 200)
	l.post("/api/action/state", M{}, sessionCookie, 401)
	stale := l.link(fixtureAdmin)
	key := hash(stale)
	record := l.h.links[key]
	record.Expires = now() - 1
	l.h.links[key] = record
	l.post("/api/auth", M{"code": stale}, nil, 400)
	cookie := l.login(l.link(fixtureAdmin))
	key = hash(cookie.Value)
	record = l.h.sessions[key]
	record.Expires = now() - 1
	l.h.sessions[key] = record
	l.post("/api/action/state", M{}, cookie, 401)
}

func TestHubPrivilegesAndRevocation(t *testing.T) {
	l := newLife(t)
	l.allow()
	for _, id := range []int64{0, -1, fixtureOwner} {
		l.reject(fixtureOwner, 0, "admin", M{"user": id})
	}
	for _, action := range []string{"admin", "install", "fingerprint", "update", "rollback"} {
		_, err := l.h.dispatch(context.Background(), fixtureAdmin, 0, 0, action, bytesOf(M{"user": 99}))
		if !errors.Is(err, denied) {
			t.Fatalf("admin allowed to use %s: %v", action, err)
		}
	}
	l.reject(fixtureAdmin, 0, "settings", M{"group": int64(-101)})
	l.reject(fixtureAdmin, 0, "settings", M{"allowPaid": true})
	l.reject(fixtureAdmin, 0, "settings", M{"budget": 999})
	l.reject(fixtureOwner, fixtureGroup, "admin", M{"user": 99})
	l.reject(99, fixtureGroup, "state", M{})
	l.reject(fixtureAdmin, fixtureGroup-1, "state", M{})
	l.call(fixtureAdmin, 0, "settings", M{"days": 45})
	sessionCookie := l.login(l.link(fixtureAdmin))
	pendingLink := l.link(fixtureAdmin)
	n := l.connected(true)
	ticket := l.ticket(n.ID)
	l.call(fixtureOwner, 0, "admin", M{"user": fixtureAdmin, "remove": true})
	if l.h.role(fixtureAdmin) || len(l.h.tickets) != 0 || len(l.h.sessions) != 0 || len(l.h.links) != 0 {
		t.Fatal("revocation incomplete")
	}
	l.reject(fixtureAdmin, fixtureGroup, "confirm", M{"ticket": ticket})
	l.call(fixtureOwner, 0, "admin", M{"user": fixtureAdmin})
	l.reject(fixtureAdmin, fixtureGroup, "confirm", M{"ticket": ticket})
	l.post("/api/auth", M{"code": pendingLink}, nil, 400)
	l.post("/api/action/state", M{}, sessionCookie, 401)
	if l.h.d.Machines[n.ID].Job != nil {
		t.Fatal("revoked confirmation became executable")
	}
}

type lifeNode struct {
	ID, Code, Command string
	Expires           int64
}

func (l *life) create(name string) lifeNode {
	l.t.Helper()
	data := l.call(fixtureOwner, 0, "newNode", M{"name": name})
	n := readLife[lifeNode](l.t, data)
	if n.ID == "" || n.Code == "" || n.Expires <= now() || strings.Contains(n.Command, n.Code) {
		l.t.Fatal("invalid agent registration or exposed code")
	}
	return n
}
func (l *life) enroll(name string, reboot bool) agent.EnrollResponse {
	l.t.Helper()
	n := l.create(name)
	payload := agent.EnrollRequest{Code: n.Code, BootID: "bootA", Hostname: "unpublished-host", Version: "test", AllowReboot: reboot}
	w := l.post(agent.EnrollPath, payload, nil, 200)
	en := readLife[agent.EnrollResponse](l.t, w.Body.Bytes())
	if en.ID != n.ID || len(en.Token) < 32 || en.Interval != l.h.d.Settings.Interval {
		l.t.Fatal("bad enrollment")
	}
	if m := l.h.d.Machines[n.ID]; m.Code != "" || m.Token != hash(en.Token) {
		l.t.Fatal("secret retained in state")
	}
	l.post(agent.EnrollPath, payload, nil, 403)
	return en
}
func (l *life) connected(reboot bool) agent.EnrollResponse {
	l.t.Helper()
	en := l.enroll("North", reboot)
	r := agent.Report{ID: en.ID, BootID: "bootA", AllowReboot: reboot, Hostname: "unpublished-host", MemTotal: 100, MemAvail: 80, CPU: 32}
	l.post(agent.ReportPath, r, en.Token, 200)
	return en
}

func TestHubAgentEnrollmentAndReports(t *testing.T) {
	l := newLife(t)
	l.allow()
	expired := l.create("Expired")
	l.h.d.Machines[expired.ID].Expires = now() - 2
	l.post(agent.EnrollPath, agent.EnrollRequest{Code: expired.Code, BootID: "bootA"}, nil, 403)
	l.h.tick(now())
	if _, ok := l.h.d.Machines[expired.ID]; ok {
		t.Fatal("expired node remains")
	}
	en := l.enroll("North", false)
	other := l.enroll("South", true)
	r := agent.Report{ID: en.ID, BootID: "bootA", RX: 120, TX: 30, CPU: 17, MemTotal: 100, MemAvail: 20}
	l.post(agent.ReportPath, r, other.Token, 403)
	l.post(agent.ReportPath, r, "wrong", 403)
	l.post(agent.ReportPath, r, nil, 403)
	l.post(agent.ReportPath, agent.Report{ID: en.ID}, en.Token, 403)
	l.call(fixtureAdmin, 0, "node", M{"id": en.ID, "name": "A", "day": 12, "units": []string{"nginx.service"}, "containers": []string{"web"}})
	l.reject(fixtureAdmin, 0, "node", M{"id": en.ID, "name": "A", "day": 12, "units": []string{"../bad-unit"}})
	res := l.post(agent.ReportPath, r, en.Token, 200)
	d := readLife[agent.Directive](t, res.Body.Bytes())
	if len(d.Units) != 1 || len(d.Containers) != 1 || d.Units[0] != "nginx.service" || d.Containers[0] != "web" || d.Reboot != nil {
		t.Fatal("bad report directive")
	}
	l.reject(fixtureAdmin, fixtureGroup, "reboot", M{"id": en.ID})
	r.RX = 220
	r.TX = 45
	l.post(agent.ReportPath, r, en.Token, 200)
	n := l.h.d.Machines[en.ID]
	if n.Used != 115 || len(n.History) != 1 || n.History[0].RAM != 80 {
		t.Fatal("unexpected traffic or memory stats")
	}
	n.Last = now() - 15
	poll := agent.PollRequest{ID: en.ID, BootID: r.BootID}
	l.post(agent.PollPath, poll, en.Token, 200)
	if n.Last >= now()-5 || n.Report.RX != 220 {
		t.Fatal("poll replaced metrics")
	}
	snapshot := string(l.call(fixtureOwner, 0, "state", M{}))
	if strings.Contains(snapshot, en.Token) || strings.Contains(snapshot, hash(en.Token)) {
		t.Fatal("token exposed to panel")
	}
	group := string(l.call(fixtureAdmin, fixtureGroup, "state", M{}))
	if strings.Contains(group, "nginx.service") || strings.Contains(group, "audit") || !strings.Contains(group, en.ID) {
		t.Fatal("group received private data or missed node")
	}
	if points := l.h.points(en.ID, now()-1000); len(points) != 1 || points[0].CPU != 17 {
		t.Fatal("missing history")
	}
	l.call(fixtureAdmin, 0, "deleteNode", M{"id": en.ID})
	l.post(agent.ReportPath, r, en.Token, 403)
	if len(l.h.points(en.ID, now()-1000)) != 0 {
		t.Fatal("history of deleted node persisted")
	}
}

func (l *life) ticket(id string) string {
	l.t.Helper()
	start := now()
	data := l.call(fixtureAdmin, fixtureGroup, "reboot", M{"id": id})
	r := readLife[struct {
		Ticket  string
		Expires int64
	}](l.t, data)
	if r.Ticket == "" || r.Expires < start+60 || r.Expires > now()+60 {
		l.t.Fatal("invalid confirmation lifetime")
	}
	return r.Ticket
}

func TestHubRebootChecks(t *testing.T) {
	l := newLife(t)
	l.allow()
	n := l.connected(true)
	node := M{"id": n.ID}
	l.reject(77, fixtureGroup, "reboot", node)
	l.reject(fixtureAdmin, fixtureGroup-1, "reboot", node)
	ticket := l.ticket(n.ID)
	confirm := M{"ticket": ticket}
	l.reject(fixtureOwner, fixtureGroup, "confirm", confirm)
	l.reject(fixtureAdmin, 0, "confirm", confirm)
	if _, err := l.h.dispatch(context.Background(), fixtureAdmin, fixtureGroup, fixtureMessage+1, "confirm", bytesOf(confirm)); err == nil {
		t.Fatal("message binding not checked")
	}
	l.call(fixtureAdmin, fixtureGroup, "cancel", confirm)
	l.reject(fixtureAdmin, fixtureGroup, "confirm", confirm)
	ticket = l.ticket(n.ID)
	j := l.h.tickets[ticket]
	j.Requested = now() - 60
	l.h.tickets[ticket] = j
	l.reject(fixtureAdmin, fixtureGroup, "confirm", M{"ticket": ticket})
	ticket = l.ticket(n.ID)
	l.call(fixtureOwner, 0, "settings", M{"group": fixtureGroup - 1})
	l.call(fixtureOwner, 0, "settings", M{"group": fixtureGroup})
	l.reject(fixtureAdmin, fixtureGroup, "confirm", M{"ticket": ticket})
	ticket = l.ticket(n.ID)
	m := l.h.d.Machines[n.ID]
	m.Report.BootID = "bootB"
	l.reject(fixtureAdmin, fixtureGroup, "confirm", M{"ticket": ticket})
	m.Last = now() - 3*int64(l.h.d.Settings.Interval)
	l.reject(fixtureAdmin, fixtureGroup, "reboot", node)
	if m.Job != nil || m.Cool != 0 {
		t.Fatal("invalid attempts armed reboot")
	}
}

func TestHubRebootOnceAcrossRestart(t *testing.T) {
	l := newLife(t)
	l.allow()
	en := l.connected(true)
	l.call(fixtureAdmin, 0, "node", M{"id": en.ID, "name": "North", "day": 1, "units": []string{"api"}, "containers": []string{"api"}})
	ticket := l.ticket(en.ID)
	start := now()
	// A duplicate callback delivered concurrently can claim the ticket only once.
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := l.h.dispatch(context.Background(), fixtureAdmin, fixtureGroup, fixtureMessage, "confirm", bytesOf(M{"ticket": ticket}))
			results <- err
		}()
	}
	wg.Wait()
	if (<-results == nil) == (<-results == nil) {
		t.Fatal("expected exactly one confirmation")
	}
	l.reject(fixtureOwner, 0, "deleteNode", M{"id": en.ID})
	poll := agent.PollRequest{ID: en.ID, BootID: "bootA"}
	w := l.post(agent.PollPath, poll, en.Token, 200)
	d := readLife[agent.Directive](t, w.Body.Bytes())
	if d.Reboot == nil || d.Reboot.ID != ticket || d.Reboot.BootID != "bootA" || d.Reboot.Expires <= now() {
		t.Fatal("missing or invalid command")
	}
	l.restart()
	w = l.post(agent.PollPath, poll, en.Token, 200)
	if readLife[agent.Directive](t, w.Body.Bytes()).Reboot != nil {
		t.Fatal("command issued twice after restart")
	}
	ack := agent.Report{ID: en.ID, BootID: "bootA", JobID: ticket, JobResult: "accepted"}
	l.post(agent.PollPath, ack, en.Token, 200)
	l.post(agent.PollPath, ack, en.Token, 403)
	l.restart()
	m := l.h.d.Machines[en.ID]
	if m.Job == nil || m.Job.Phase != "accepted" {
		t.Fatal("lost reboot job across panel restart")
	}
	rep := agent.Report{ID: en.ID, BootID: "bootB", AllowReboot: true, Services: []agent.Service{{Kind: "systemd", Name: "api", State: "running"}, {Kind: "docker", Name: "old", State: "running"}}}
	l.post(agent.ReportPath, rep, en.Token, 200)
	if m.Job == nil || m.Job.Phase != "boot" {
		t.Fatal("wrong service considered recovered")
	}
	rep.Services[1].Name = "api"
	rep.Services[1].State = "unknown"
	l.post(agent.ReportPath, rep, en.Token, 200)
	if m.Job == nil {
		t.Fatal("unknown state considered recovered")
	}
	rep.Services[1].State = "running"
	rep.Services = append(rep.Services, agent.Service{Kind: "docker", Name: "old", State: "stopped"})
	l.post(agent.ReportPath, rep, en.Token, 200)
	if m.Job != nil {
		t.Fatal("service recovery not recognized")
	}
	l.restart()
	cool := l.h.d.Machines[en.ID].Cool
	if cool < start+300 || cool > now()+300 {
		t.Fatal("wrong cooldown after restart")
	}
	l.reject(fixtureOwner, 0, "reboot", M{"id": en.ID})
	l.reject(fixtureAdmin, fixtureGroup, "confirm", M{"ticket": ticket})
	l.h.d.Machines[en.ID].Cool = now() - 1
	l.ticket(en.ID)
}

func TestHubRevokeConfirmedCommand(t *testing.T) {
	for _, mode := range []string{"revoked", "new-group", "sent", "expired"} {
		t.Run(mode, func(t *testing.T) {
			l := newLife(t)
			l.allow()
			en := l.connected(true)
			ticket := l.ticket(en.ID)
			l.call(fixtureAdmin, fixtureGroup, "confirm", M{"ticket": ticket})
			poll := agent.PollRequest{ID: en.ID, BootID: "bootA"}
			if mode == "sent" {
				w := l.post(agent.PollPath, poll, en.Token, 200)
				if readLife[agent.Directive](t, w.Body.Bytes()).Reboot == nil {
					t.Fatal("command not sent")
				}
			}
			switch mode {
			case "new-group":
				l.call(fixtureOwner, 0, "settings", M{"group": fixtureGroup - 1})
				l.call(fixtureOwner, 0, "settings", M{"group": fixtureGroup})
			case "expired":
				l.h.d.Machines[en.ID].Job.Accepted = now() - 45
			default:
				l.call(fixtureOwner, 0, "admin", M{"user": fixtureAdmin, "remove": true})
				l.call(fixtureOwner, 0, "admin", M{"user": fixtureAdmin})
			}
			w := l.post(agent.PollPath, poll, en.Token, 200)
			if readLife[agent.Directive](t, w.Body.Bytes()).Reboot != nil || l.h.d.Machines[en.ID].Job != nil {
				t.Fatal("old command revived")
			}
			ack := agent.Report{ID: en.ID, BootID: "bootA", JobID: ticket, JobResult: "accepted"}
			l.post(agent.PollPath, ack, en.Token, 403)
		})
	}
}

func TestHubAlertRules(t *testing.T) {
	l := newLife(t)
	en := l.enroll("North", false)
	node := M{"id": en.ID, "name": "North", "units": []string{"api"}, "day": 1}
	l.call(fixtureOwner, 0, "node", node)
	m := l.h.d.Machines[en.ID]
	r := agent.Report{ID: en.ID, BootID: "bootA", CPU: 91, MemTotal: 100, MemAvail: 9, Disks: []agent.Disk{{Mount: "/", Total: 100, Free: 14}}, Services: []agent.Service{{Kind: "systemd", Name: "api", State: "stopped"}}}
	prefix := "n:" + en.ID + ":"
	assertAlert := func(key string, active bool) {
		t.Helper()
		if _, ok := l.h.d.Alerts[prefix+key]; ok != active {
			t.Fatalf("expected %s=%v", key, active)
		}
	}
	start := now() - 360
	for second := int64(0); second < 300; second += 30 {
		l.h.record(m, r, start+second)
		assertAlert("cpu", false)
		assertAlert("ram", false)
		assertAlert("disk:/", true)
		assertAlert("unit:systemd:api", true)
	}
	l.h.record(m, r, start+300)
	assertAlert("cpu", true)
	assertAlert("ram", true)
	count := len(l.h.d.Audit)
	l.h.record(m, r, start+330)
	if len(l.h.d.Audit) != count {
		t.Fatal("duplicate notifications")
	}
	delete(node, "units")
	l.call(fixtureOwner, 0, "node", node)
	assertAlert("unit:systemd:api", false)
	r.CPU = 90
	r.MemAvail = 10
	r.Disks[0].Free = 15
	l.h.record(m, r, start+360)
	assertAlert("cpu", false)
	assertAlert("ram", false)
	assertAlert("disk:/", false)
	assertAlert("unit:systemd:api", false)
	at := max(m.Last, m.Created) + 3*int64(l.h.d.Settings.Interval)
	l.h.tick(at - 1)
	assertAlert("offline", false)
	l.h.tick(at)
	assertAlert("offline", true)
	l.h.record(m, r, at+1)
	assertAlert("offline", false)
}

func TestHubServicePrivacyAndEdit(t *testing.T) {
	l := newLife(t)
	l.allow()
	en := l.connected(false)
	c := M{"name": "Public edge", "kind": "vless", "host": "secret.example.org", "sni": "front.example.org", "public": true}
	id := readLife[struct{ ID string }](t, l.call(fixtureAdmin, 0, "saveService", c)).ID
	l.reject(fixtureAdmin, 0, "saveService", c)
	l.reject(fixtureAdmin, 0, "addMany", M{"items": []M{{"kind": "web", "host": "different.example.org", "name": "Other"}, c}})
	if len(l.h.services) != 1 {
		t.Fatal("partial bulk write on validation error")
	}
	private := M{"name": "Secret service", "kind": "web", "host": "private.example.org"}
	l.call(fixtureOwner, 0, "saveService", private)
	pub := l.h.services[id]
	failure := checks.Result{Region: "RU", State: "down", At: now() - 20, Failed: 3, Total: 3, Note: "hidden-instance-note"}
	pub.Apply([]checks.Result{failure}, 30)
	failure.At = now() - 10
	pub.Apply([]checks.Result{failure}, 30)
	l.h.alert("s:"+id+":RU", "internal alarm", true)
	req := httptest.NewRequest("GET", l.cfg.URL+"/api/public", nil)
	w := l.request(req, 200)
	raw := w.Body.String()
	for _, s := range []string{id, en.ID, en.Token, "North", "secret.example.org", "private.example.org", "front.example.org", "Secret service", "internal alarm", "hidden-instance-note", "admins", "audit", "settings", "nodes"} {
		if strings.Contains(raw, s) {
			t.Fatalf("public state leaked %q", s)
		}
	}
	for _, s := range []string{"Public edge", "history", "down", "RU"} {
		if !strings.Contains(raw, s) {
			t.Fatalf("public state missing %q", s)
		}
	}
	c["id"] = id
	c["name"] = "Renamed"
	c["interval"] = 35
	l.call(fixtureAdmin, 0, "saveService", c)
	l.restart()
	pub = l.h.services[id]
	if pub.Name != "Renamed" || pub.Interval != 35 || len(pub.History) != 2 || !pub.Results[0].Incident {
		t.Fatal("metadata edit reset service history")
	}
	c["paused"] = true
	l.call(fixtureAdmin, 0, "saveService", c)
	if strings.Contains(string(l.h.public()), "Renamed") {
		t.Fatal("paused service exposed")
	}
	c["host"] = "new.example.org"
	c["paused"] = false
	l.call(fixtureAdmin, 0, "saveService", c)
	if len(pub.History) > 0 || pub.Last != 0 || len(pub.Results) > 0 || len(l.h.d.Alerts) > 0 {
		t.Fatal("changed endpoint inherited history or alerts")
	}
	l.call(fixtureAdmin, 0, "deleteService", M{"id": id})
	l.restart()
	if l.h.services[id] != nil {
		t.Fatal("deleted service restored after restart")
	}
}

func TestHubHistoryPruning(t *testing.T) {
	l := newLife(t)
	l.call(fixtureOwner, 0, "settings", M{"days": 1, "budget": 317})
	n := l.enroll("North", false)
	other := l.enroll("South", false)
	start := now() - 300
	// Use more than one leaf page, interleaving nearby keys for another node.
	for i := 0; i < 80; i++ {
		p := Point{At: start + int64(i), CPU: float64(i)}
		for _, id := range []string{n.ID, other.ID} {
			m := l.h.d.Machines[id]
			m.History = append(m.History, p)
		}
		l.h.persist(n.ID, other.ID)
	}
	l.h.cleanup(start + 86400 + 45)
	l.restart()
	for _, id := range []string{n.ID, other.ID} {
		points := l.h.points(id, start)
		if len(points) != 35 || points[0].At != start+45 || points[34].At != start+79 {
			t.Fatalf("retention should preserve only 35 recent rows, got %d", len(points))
		}
	}
	l.call(fixtureOwner, 0, "deleteNode", M{"id": n.ID})
	l.restart()
	if len(l.h.points(n.ID, start)) != 0 || len(l.h.points(other.ID, start)) != 35 {
		t.Fatal("removing one node must delete all and only its rows")
	}
	state := readLife[struct{ Quota checks.Quota }](t, l.h.snapshot(fixtureOwner))
	if state.Quota.Budget != 317 {
		t.Fatalf("snapshot quota should use current settings, got %d", state.Quota.Budget)
	}
}

func TestHubServiceHistoryRetention(t *testing.T) {
	l := newLife(t)
	cfg := M{"kind": "web", "host": "first.example.org", "name": "First"}
	id := readLife[struct{ ID string }](t, l.call(fixtureOwner, 0, "saveService", cfg)).ID
	other := readLife[struct{ ID string }](t, l.call(fixtureOwner, 0, "saveService", M{"kind": "web", "host": "second.example.org", "name": "Second"})).ID
	end := now() - 15
	start := end - 650*60
	add := func(id string, at int64, ms float64) {
		l.h.services[id].Apply([]checks.Result{
			{Region: "RU", At: at, State: "up", Total: 3, OK: 3, Ms: ms},
			{Region: "DE", At: at, State: "up", Total: 3, OK: 3, Ms: ms},
		}, 30)
	}
	points := func(id string, hours int) []checks.Sample {
		t.Helper()
		return readLife[struct{ Points []checks.Sample }](t, l.call(fixtureOwner, 0, "history", M{"id": id, "hours": hours})).Points
	}
	count := func(id string, want int) {
		t.Helper()
		if err := l.h.db.View(func(tx *bolt.Tx) error {
			b := tx.Bucket([]byte(serviceHistory)).Bucket([]byte(id))
			if want == 0 && b != nil {
				t.Error("archive not dropped")
			}
			if want > 0 && (b == nil || b.Stats().KeyN != want) {
				t.Errorf("expected %d stored samples", want)
			}
			if v := tx.Bucket([]byte("services")).Get([]byte(id)); v != nil && len(readLife[checks.Service](t, v).History) > 0 {
				t.Error("service record duplicates sample data")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for at := start; at < end; at += 60 {
		add(id, at, 15)
	}
	add(other, end, 40)
	l.h.persist(id, other)
	count(id, 650)
	add(id, end, 20)
	l.h.persist(id)
	add(id, end, 33)
	l.h.persist(id)
	count(id, 651)
	if len(l.h.services[id].History) != 120 {
		t.Fatal("unbounded recent history")
	}
	l.restart()
	hot := l.h.services[id].History
	if len(hot) != 120 || hot[0].At != end-119*60 || hot[119].Ms != 33 {
		t.Fatal("recent tail lost after restart")
	}
	p := points(id, 0)
	if len(p) != 500 || p[0].At != start || p[len(p)-1].At != end || p[len(p)-1].Ms != 33 {
		t.Fatalf("chart did not span retained range (%d samples)", len(p))
	}
	for i := 1; i < len(p); i++ {
		if p[i].At <= p[i-1].At || p[i].Regions["DE"] != "up" {
			t.Fatal("ordering or regional details lost")
		}
	}
	if p := points(id, 1); len(p) != 60 || p[0].At != end-59*60 {
		t.Fatal("hour selection not respected")
	}
	cfg["id"] = id
	cfg["name"] = "Renamed"
	l.call(fixtureOwner, 0, "saveService", cfg)
	count(id, 651)
	l.h.cleanup(end + 30*86400 - 200*60)
	count(id, 201)
	if p := points(id, 0); len(p) != 201 || p[0].At != end-200*60 {
		t.Fatal("cold-only pruning skipped keys")
	}
	l.h.cleanup(end + 30*86400 - 10*60)
	l.restart()
	count(id, 11)
	if len(l.h.services[id].History) != 11 || len(points(id, 0)) != 11 {
		t.Fatal("expired rows restored")
	}
	cfg["host"] = "changed.example.org"
	l.call(fixtureOwner, 0, "saveService", cfg)
	l.restart()
	count(id, 0)
	if len(points(id, 0)) != 0 {
		t.Fatal("changed target inherited old series")
	}
	add(id, end, 17)
	l.h.persist(id)
	l.call(fixtureOwner, 0, "deleteService", M{"id": id})
	l.restart()
	count(id, 0)
	count(other, 1)
	l.reject(fixtureOwner, 0, "history", M{"id": id})
	if p := points(other, 0); len(p) != 1 || p[0].Ms != 40 {
		t.Fatal("unrelated series damaged")
	}
}
