package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func signedUpdate(t *testing.T, data string, arch string) Update {
	t.Helper()
	pub, secret, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	old := PublicKey
	t.Cleanup(func() { PublicKey = old })
	PublicKey = base64.StdEncoding.EncodeToString(pub)
	u := Update{ID: "v_HQ72-o", Version: "v0.10.0", Expires: time.Now().Unix() + 180}
	message := fmt.Sprintf("%s\n%s\n%x", "zefir-agent-linux-"+arch, u.Version, sha256.Sum256([]byte(data)))
	u.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(secret, []byte(message)))
	return u
}

func TestUpdateProof(t *testing.T) {
	const payload = "test release contents"
	u := signedUpdate(t, payload, runtime.GOARCH)
	if !verifyUpdate(u, []byte(payload)) || verifyUpdate(u, []byte(payload+"!")) {
		t.Fatal("proof must be bound to the exact binary")
	}
	u.Version = "v0.10.1"
	if verifyUpdate(u, []byte(payload)) {
		t.Fatal("version substitution")
	}
	u = signedUpdate(t, payload, "other-architecture")
	if verifyUpdate(u, []byte(payload)) {
		t.Fatal("architecture substitution")
	}
	PublicKey = ""
	if verifyUpdate(u, []byte(payload)) {
		t.Fatal("empty trust root")
	}
}

func TestUpdateDownload(t *testing.T) {
	const payload = "approved worker"
	u := signedUpdate(t, payload, runtime.GOARCH)
	e := newEndpoint("https://panel.test/hub", "key")
	calls := 0
	var mode string
	e.client.Transport = mockRoundTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != "GET" || req.URL.String() != "https://panel.test/hub/api/agent/update/"+u.ID || req.Header.Get("Authorization") != "Bearer key" {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL)
		}
		switch mode {
		case "redirect":
			r := response(307, "")
			r.Header.Set("Location", "https://other.test/")
			return r, nil
		case "tampered":
			return response(200, payload+"!"), nil
		case "oversized":
			r := response(200, payload)
			r.ContentLength = maxUpdateSize + 1
			return r, nil
		case "network":
			return nil, errors.New("secret data")
		default:
			return response(200, payload), nil
		}
	})
	ctx := context.Background()
	raw, reason := e.download(ctx, u, "v0.9.9")
	if string(raw) != payload || reason != "" || calls != 1 {
		t.Fatal("failed valid release", reason, calls)
	}
	for _, mode = range []string{"redirect", "tampered", "oversized", "network"} {
		if b, msg := e.download(ctx, u, "v0.2.0"); b != nil || msg == "" || strings.Contains(msg, "secret") {
			t.Error(mode, msg)
		}
	}
	if calls != 5 {
		t.Fatal("redirect followed")
	}
	for _, value := range []string{"../id", "a/b", "a?token=1", "", strings.Repeat("x", 65)} {
		bad := u
		bad.ID = value
		if _, msg := e.download(ctx, bad, "v0.2.0"); msg != updateRejected {
			t.Error("accepted ID", value)
		}
	}
	for _, value := range []string{"v0.9.2", "v0.10.0", "v0.11.0-beta", "v0.11.00", "v0.11", "dev", ""} {
		bad := u
		bad.Version = value
		if _, msg := e.download(ctx, bad, "v0.10.0"); msg != updateRejected {
			t.Error("accepted version", value)
		}
	}
	u.Expires = time.Now().Unix()
	if _, msg := e.download(ctx, u, "v0.2.0"); msg != updateRejected || calls != 5 {
		t.Fatal("invalid command sent HTTP request")
	}
}

func TestWorkerRollbackAndReplay(t *testing.T) {
	dir := t.TempDir()
	s, err := loadUpdates(dir)
	if err != nil {
		t.Fatal(err)
	}
	first := signedUpdate(t, "first", runtime.GOARCH)
	stage := func(u *Update) {
		t.Helper()
		if ok, err := s.begin(dir, u); !ok || err != nil {
			t.Fatal("stage", ok, err)
		}
		if err := os.WriteFile(workerPath(dir, u), []byte("stub"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	stage(&first)
	if s.Current != nil {
		t.Fatal("promoted before first report")
	}
	if err := s.confirm(dir); err != nil {
		t.Fatal(err)
	}
	next := first
	next.ID = "next"
	next.Version = "v0.11.0"
	stage(&next)
	// A crash before readiness must never make this candidate active.
	s, err = loadUpdates(dir)
	if err != nil || s.Pending != nil || s.Current == nil || *s.Current != first || s.FailureID != next.ID || s.Failure != updateStartup {
		t.Fatal("rollback", s, err)
	}
	if _, err := os.Stat(workerPath(dir, &next)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed image left on disk")
	}
	if _, err := os.Stat(workerPath(dir, &first)); err != nil {
		t.Fatal("known good image lost")
	}
	if err = s.confirm(dir); err != nil {
		t.Fatal(err)
	}
	if s.FailureID != "" || s.Failure != "" {
		t.Fatal("failure acknowledgement not cleared")
	}
	s, err = loadUpdates(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.begin(dir, &next); ok || err != nil {
		t.Fatal("failed job was replayed")
	}
	next.ID = "new-job"
	stage(&next)
	if err = s.confirm(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(workerPath(dir, &first)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("superseded image left on disk")
	}
	s, err = loadUpdates(dir)
	if err != nil || s.Current == nil || *s.Current != next || s.Pending != nil {
		t.Fatal("promotion lost", err)
	}
}

func TestUnsafeUpdateState(t *testing.T) {
	dir := t.TempDir()
	bad := &updateState{Pending: &Update{ID: "../../elsewhere"}, Tried: map[string]int64{}}
	if err := bad.save(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := loadUpdates(dir); err == nil {
		t.Fatal("unsafe local image path accepted")
	}
}

func TestCheckID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte("{\"id\":\"a\",\"token\":\"sensitive\",\"panel\":\"https://hub.example\"}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkID(path, "a"); err != nil {
		t.Fatal(err)
	}
	if err := checkID(path, "b"); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal("wrong ID or token leaked")
	}
	if err := checkID(path+"missing", "a"); err == nil {
		t.Fatal("missing config")
	}
}
