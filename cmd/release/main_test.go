package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

func TestSource(t *testing.T) {
	for _, tt := range []struct {
		base, repo, want string
	}{
		{"", "some-org/Test_Hub.2", "https://github.com/some-org/Test_Hub.2/releases/download/v1.12.3"},
		{"https://example.org/hub/", "", "https://example.org/hub"},
		{"", "", ""},
	} {
		got, err := source("v1.12.3", tt.base, tt.repo)
		if err != nil || got != tt.want {
			t.Errorf("source(%q, %q) = %q, %v, want %q", tt.base, tt.repo, got, err, tt.want)
		}
	}
	for _, tt := range []struct{ tag, base, repo string }{
		{"v1.2", "", "org/hub"},
		{"v1.2.3;exit", "", "org/hub"},
		{"v1.2.3", "https://example.org", "org/hub"},
		{"v1.2.3", "http://example.org", ""},
		{"v1.2.3", "", "org/../name"},
		{"v1.2.3", "", "org/name\n"},
		{"v1.2.3", "", "org/$(whoami)"},
	} {
		if _, err := source(tt.tag, tt.base, tt.repo); err == nil {
			t.Errorf("accepted invalid release source %+v", tt)
		}
	}
}

func TestInstallerDefaults(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	template := strings.ReplaceAll(string(raw), "\r\n", "\n")
	plain, err := installerDefaults(template, "", nil)
	if err != nil || plain != template {
		t.Fatalf("local installer changed: %v", err)
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []ed25519.PublicKey{nil, pub} {
		script, err := installerDefaults(template, "some-org/Test_Hub.2", key)
		if err != nil {
			t.Fatal(err)
		}
		_, defaults, ok := strings.Cut(script, "if (( check )); then")
		wantRepo := `ZEFIR_REPO=${ZEFIR_REPO:-${repo:-some-org/Test_Hub.2}}`
		if key != nil {
			wantRepo = "ZEFIR_REPO='some-org/Test_Hub.2'"
		}
		if !ok || !strings.Contains(defaults, wantRepo) {
			t.Fatal("repo default or option precedence missing")
		}
		want := "ZEFIR_PUBLIC_KEY='" + base64.StdEncoding.EncodeToString(pub) + "'"
		if strings.Contains(defaults, want) != (key != nil) {
			t.Fatal("invalid update key default")
		}
	}
	if _, err := installerDefaults("template without settings", "org/hub", pub); err == nil {
		t.Fatal("missing installer settings did not fail the build")
	}
}
