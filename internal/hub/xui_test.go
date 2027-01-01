package hub

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestXUIIntegration(t *testing.T) {
	t.Setenv("ZEFIR_XUI_URL", "https://env.example.org/private/")
	t.Setenv("ZEFIR_XUI_TOKEN", "env-secret")
	l := newLife(t)
	l.allow()
	for _, action := range []string{"xuiSettings", "xuiTest", "xuiSave", "xuiReset"} {
		l.reject(fixtureAdmin, 0, action, nil)
		l.reject(fixtureOwner, fixtureOwner, action, nil)
	}
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.Method != "GET" || r.URL.Path != "/custom/panel/api/server/getConfigJson" {
			t.Error("wrong request")
		}
		if r.Header.Get("Authorization") != "Bearer saved-secret" {
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, `{"success":true,"obj":{"outbounds":[{"tag":"DE","protocol":"vless","settings":{"address":"1.1.1.1","port":443,"id":"private-user"},"streamSettings":{"security":"reality","realitySettings":{"serverName":"example.org"}}}]}}`)
	}))
	defer server.Close()
	url := server.URL + "/custom/"
	cfg := M{"url": url, "token": "saved-secret"}
	run := func(action string, data M) string {
		response := string(l.call(fixtureOwner, 0, action, data))
		for _, secret := range []string{"env-secret", "saved-secret", "private-user"} {
			if strings.Contains(response, secret) {
				t.Fatal("secret in response")
			}
		}
		return response
	}
	if !strings.Contains(run("xuiSettings", nil), "env.example.org") {
		t.Fatal("env fallback missing")
	}
	if !strings.Contains(run("xuiTest", cfg), `"compatible":1`) || l.h.xuiSaved {
		t.Fatal("test should not save")
	}
	run("xuiSave", cfg)
	if !strings.Contains(run("xraySources", nil), `"DE"`) {
		t.Fatal("source not updated")
	}
	if info, err := os.Stat(l.h.xuiFile()); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("file permissions")
	}
	for _, who := range []int64{fixtureOwner, fixtureAdmin} {
		v := string(l.h.snapshot(who))
		if strings.Contains(v, "saved-secret") || strings.Contains(v, "/custom/") {
			t.Fatal("private settings in state")
		}
	}
	l.restart()
	if !strings.Contains(run("xuiSettings", nil), url) {
		t.Fatal("missing saved URL")
	}
	before := count.Load()
	l.reject(fixtureOwner, 0, "xuiTest", M{"url": url + "other"})
	if count.Load() != before {
		t.Fatal("forwarded token to different URL")
	}
	l.reject(fixtureOwner, 0, "xuiSave", M{"url": url, "token": "wrong"})
	run("xuiTest", M{"url": url})
	run("xuiReset", nil)
	if l.h.xuiSaved || l.h.xui.Token != "env-secret" {
		t.Fatal("reset failed")
	}
}
