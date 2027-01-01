package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSignedReleaseReproducible(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-compiles a small fixture for amd64 and arm64")
	}
	const (
		tag  = "v0.2.0"
		repo = "some-org/Test_Hub.2"
		path = "deploy/signatures/v0.2.0.json"
	)
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	template := read("../../deploy/install.sh")
	agentMenu := read("../../deploy/menu-agent.sh")
	panelMenu := read("../../deploy/menu-panel.sh")
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	write("go.mod", []byte("module zefir\n\ngo 1.26.1\n"))
	write("deploy/install.sh", template)
	write("deploy/menu-agent.sh", agentMenu)
	write("deploy/menu-panel.sh", panelMenu)
	write("internal/agent/types.go", []byte("package agent\nvar PublicKey, Version string\n"))
	for _, kind := range []string{"agent", "hub"} {
		write("cmd/zefir-"+kind+"/main.go", []byte("package main\nimport \"zefir/internal/agent\"\nfunc main(){println(\""+kind+"\",agent.PublicKey,agent.Version)}\n"))
	}
	pub, secret, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	write("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	if err = release("local", tag, "", repo, "key.pem", "", path); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove("key.pem"); err != nil {
		t.Fatal(err)
	}
	if err = release("rebuilt", tag, "", repo, "", path, ""); err != nil {
		t.Fatal(err)
	}
	p, err := loadProof(path, tag, repo)
	if err != nil || !bytes.Equal(pub, p.PublicKey) {
		t.Fatalf("unexpected public key: %v", err)
	}
	files, err := os.ReadDir("rebuilt")
	if err != nil || len(files) != 10 {
		t.Fatalf("expected 10 assets, got %d: %v", len(files), err)
	}
	for _, f := range files {
		name := f.Name()
		data := read(filepath.Join("rebuilt", name))
		if !bytes.Equal(data, read(filepath.Join("local", name))) {
			t.Fatalf("artifact differs: %s", name)
		}
		if strings.HasSuffix(name, ".sig") || name == "SHA256SUMS" {
			continue
		}
		if !bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString(pub))) {
			t.Fatalf("key not embedded in %s", name)
		}
		if name == "install.sh" {
			if bytes.Contains(data, []byte("# include:")) || !bytes.Contains(data, []byte("update_panel()")) ||
				!bytes.Contains(data, []byte("install_agent()")) {
				t.Fatal("incomplete menu")
			}
			if !bytes.Contains(data, []byte("bundle_version='"+tag+"'")) {
				t.Fatal("installer missing bundle version")
			}
			continue
		}
		signature := read(filepath.Join("rebuilt", name+".sig"))
		message := fmt.Sprintf("%s\n%s\n%x", name, tag, sha256.Sum256(data))
		if !ed25519.Verify(pub, []byte(message), signature) {
			t.Fatalf("signature rejected by updater: %s", name)
		}
	}
	if _, err := loadProof(path, tag, "different/owner"); err == nil {
		t.Fatal("accepted another repository")
	}
	if _, err := loadProof(path, "v0.2.1", repo); err == nil {
		t.Fatal("accepted another version")
	}
	const agent = "zefir-agent-linux-arm64"
	entry := p.Binaries[agent]
	if _, err := p.binary(agent, strings.Repeat("0", 64), nil); err == nil {
		t.Fatal("accepted a different executable")
	}
	entry.Signature[0] ^= 1
	if _, err := p.binary(agent, entry.SHA256, nil); err == nil {
		t.Fatal("accepted an invalid agent signature")
	}
	edited, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	write("edited.json", edited)
	if _, err := loadProof("edited.json", tag, repo); err == nil {
		t.Fatal("accepted a modified manifest")
	}
	write("deploy/install.sh", append(template, []byte("\n# changed\n")...))
	if err = release("rejected", tag, "", repo, "", path, ""); err == nil || !strings.Contains(err.Error(), "install.sh") {
		t.Fatalf("expected installer checksum failure, got %v", err)
	}
	if files, err := os.ReadDir("rejected"); err != nil || len(files) != 0 {
		t.Fatal("unverified release was exported")
	}
}
