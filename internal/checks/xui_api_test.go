package checks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestXUIOnlyReadsConfiguration(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" || r.URL.RequestURI() != "/private/panel/api/server/getConfigJson" || r.Header.Get("Authorization") != "Bearer test-token" || r.ContentLength != 0 {
			t.Error("unexpected request to 3x-ui")
			w.WriteHeader(403)
			return
		}
		fmt.Fprint(w, `{"success":true,"obj":{"inbounds":[{"secret":"client-data"}],"outbounds":[{"tag":"direct","protocol":"freedom"},{"tag":"DE","protocol":"vless","settings":{"vnext":[{"address":"edge.example.org","port":"443","users":[{"id":"private-id"}]}]},"streamSettings":{"security":"reality","network":"tcp","realitySettings":{"serverName":"example.org"}}}]}}`)
	}))
	defer server.Close()
	t.Setenv("ZEFIR_XUI_URL", server.URL+"/private/")
	t.Setenv("ZEFIR_XUI_TOKEN", "test-token")
	s := XraySources()[0]
	if s.config != "" || s.api == nil {
		t.Fatal("file fallback for 3x-ui")
	}
	s.binary = filepath.Join(t.TempDir(), "xray")
	if err := os.WriteFile(s.binary, nil, 0700); err != nil {
		t.Fatal(err)
	}
	s.Inspect(context.Background())
	if s.Note != "" || s.Total != 2 || len(s.Tags) != 1 || s.Tags[0] != "DE" {
		t.Fatal(s.Note)
	}
	c := Config{Source: "3x-ui", Outbound: "DE"}
	if _, err := s.resolve(context.Background(), &c); err != nil || c.Host != "edge.example.org" || c.Port != 443 {
		t.Fatal(err)
	}
	var selected int
	s.readProfiles(context.Background(), "", func(p profile) { selected++ })
	if selected != 1 || requests.Load() != 3 {
		t.Fatal("unexpected API count")
	}
	b, _ := json.Marshal([]any{c, s})
	for _, secret := range []string{"private-id", "client-data", "test-token", server.URL} {
		if strings.Contains(string(b), secret) {
			t.Fatal("leaked credential")
		}
	}
}

func TestXUIRejectsRedirectAndSensitiveErrors(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "GET" {
			t.Error("non-GET request")
		}
		switch requests.Load() {
		case 1:
			http.Redirect(w, r, "/login", http.StatusTemporaryRedirect)
		case 2:
			w.WriteHeader(401)
		default:
			fmt.Fprint(w, `{"success":false,"msg":"private-data"}`)
		}
	}))
	defer server.Close()
	for i := 1; i <= 3; i++ {
		_, err := (xuiAPI{server.URL, "sample-token"}).fetch(context.Background())
		if err == nil || requests.Load() != int32(i) || strings.Contains(err.Error(), "private-data") {
			t.Fatal("unexpected redirect or error disclosure")
		}
	}
	for _, base := range []string{"http://example.org", "https://user:pass@example.org", "https://example.org/?token=value", ""} {
		if _, err := (xuiAPI{base, "sample-token"}).fetch(context.Background()); err == nil {
			t.Fatal("invalid address accepted")
		}
	}
}
