package hub

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type assetTransport func(*http.Request) (*http.Response, error)

func (f assetTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestReleaseSignatureAndVersion(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Data: t.TempDir(), Repo: "org/project", PublicKey: base64.StdEncoding.EncodeToString(pub)}
	if err = os.Mkdir(filepath.Join(c.Data, "versions"), 0700); err != nil {
		t.Fatal(err)
	}
	name := "zefir-hub-linux-" + runtime.GOARCH
	tag := "v0.10.0"
	content := "test program"
	sig := ed25519.Sign(priv, []byte(fmt.Sprintf("%s\n%s\n%x", name, tag, sha256.Sum256([]byte(content)))))
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = assetTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != "github.com" || !strings.HasPrefix(req.URL.Path, "/org/project/releases/download/") {
			return nil, fmt.Errorf("unexpected URL")
		}
		b := content
		if strings.HasSuffix(req.URL.Path, ".sig") {
			b = string(sig)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(b))}, nil
	})
	if err := c.stage(context.Background(), tag); err != nil {
		t.Fatal(err)
	}
	if err := c.stage(context.Background(), "v9.0.0"); err == nil {
		t.Fatal("wrong version accepted")
	}
	content = "changed"
	if err := c.stage(context.Background(), tag); err == nil {
		t.Fatal("corrupt payload accepted")
	}
	file, err := os.ReadFile(c.file(tag))
	if err != nil || string(file) != "test program" {
		t.Fatal("staged file was changed", err)
	}
	if !newer("v0.10.0", "v0.9.9") || newer("v1.0.0", "v1.0.0") || newer("v1.0.2", "v1.1.0") || newer("v2.0.0-beta", "v1.0.0") {
		t.Fatal("version checks")
	}
}

func TestActivationBecomesVisible(t *testing.T) {
	c := Config{Data: t.TempDir(), Version: "v0.2.0", Owner: 1}
	h, err := open(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	defer h.db.Close()
	x := tracking{Current: "v0.1.0", Pending: "v0.2.0"}
	if err = c.saveTrack(x); err != nil {
		t.Fatal(err)
	}
	h.d.Release = release{Latest: c.Version, Status: "Переключение на " + c.Version}
	h.syncActivation()
	if len(h.d.Release.Previous) != 0 {
		t.Fatal("pending is not live")
	}
	x = tracking{Current: c.Version, Previous: []string{"v0.1.0"}, Status: "Запущена " + c.Version}
	if err = c.saveTrack(x); err != nil {
		t.Fatal(err)
	}
	h.syncActivation()
	if r := h.d.Release; r.Status != x.Status || !slices.Equal(r.Previous, x.Previous) || r.Available {
		t.Fatalf("release %+v", r)
	}
}
