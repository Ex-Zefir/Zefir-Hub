package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"
)

const (
	maxUpdateSize   = 64 << 20
	updateRejected  = "Недействительная команда обновления"
	updateDownload  = "Не удалось загрузить обновление"
	updateSignature = "Не удалось проверить подпись обновления"
	updateStorage   = "Не удалось сохранить обновление"
	updateStartup   = "Сбой запуска новой версии. Выполнен откат"
)

var validUpdateID = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
var releaseTag = regexp.MustCompile("^v[0-9]+[.][0-9]+[.][0-9]+$")

func validVersion(v string) bool {
	return len(v) <= 64 && releaseTag.MatchString(v) && version.IsValid("go"+v[1:])
}

func newer(v, current string) bool {
	return validVersion(v) && validVersion(current) && version.Compare("go"+v[1:], "go"+current[1:]) > 0
}

func decode64(s string, size int) []byte {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(s)
	}
	if err != nil || len(b) != size {
		return nil
	}
	return b
}

func updateKey() ed25519.PublicKey {
	return decode64(PublicKey, ed25519.PublicKeySize)
}

func verifyUpdate(u Update, data []byte) bool {
	key := updateKey()
	if len(key) == 0 || !validVersion(u.Version) || len(data) == 0 || len(data) > maxUpdateSize {
		return false
	}
	message := fmt.Sprintf("zefir-agent-linux-%s\n%s\n%x", runtime.GOARCH, u.Version, sha256.Sum256(data))
	return ed25519.Verify(key, []byte(message), decode64(u.Signature, ed25519.SignatureSize))
}

// Only the enrolled HTTPS origin may receive the token. Never trust a URL
// supplied by a directive, including a redirect from the panel itself.
func (e *endpoint) download(ctx context.Context, u Update, current string) ([]byte, string) {
	panel, err := panelURL(e.panel)
	if err != nil || !validUpdateID.MatchString(u.ID) || !newer(u.Version, current) || u.Expires <= time.Now().Unix() {
		return nil, updateRejected
	}
	if len(updateKey()) == 0 || len(decode64(u.Signature, ed25519.SignatureSize)) == 0 {
		return nil, updateSignature
	}
	ctx, cancel := context.WithDeadline(ctx, time.Unix(u.Expires, 0))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, panel+"/api/agent/update/"+u.ID, nil)
	if err != nil {
		return nil, updateRejected
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	req.Header.Set("User-Agent", "zefir-agent/"+current)
	client := *e.client
	client.Timeout = 60 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, updateDownload
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > maxUpdateSize {
		return nil, updateDownload
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxUpdateSize+1))
	if err != nil || len(raw) > maxUpdateSize || ctx.Err() != nil {
		return nil, updateDownload
	}
	if !verifyUpdate(u, raw) {
		return nil, updateSignature
	}
	return raw, ""
}

// Current is the last worker to successfully submit metrics. A nil Current
// refers to the original, root-owned executable. Pending is never resumed
// across a supervisor crash, power failure or service restart.
type updateState struct {
	Current   *Update
	Pending   *Update
	FailureID string
	Failure   string
	Tried     map[string]int64
}

func workerPath(dir string, u *Update) string {
	if u == nil || !validUpdateID.MatchString(u.ID) {
		return ""
	}
	return filepath.Join(dir, "worker-"+u.ID)
}

func (s *updateState) save(dir string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, "updates.json"), b, 0600, -1)
}

func loadUpdates(dir string) (*updateState, error) {
	s := &updateState{Tried: make(map[string]int64)}
	data, err := os.ReadFile(filepath.Join(dir, "updates.json"))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil || json.Unmarshal(data, s) != nil || s.Tried == nil ||
		(s.Current != nil && workerPath(dir, s.Current) == "") ||
		(s.Pending != nil && workerPath(dir, s.Pending) == "") ||
		(s.FailureID != "" && !validUpdateID.MatchString(s.FailureID)) {
		return nil, errors.New(updateStorage)
	}
	switch s.Failure {
	case "", updateRejected, updateDownload, updateSignature, updateStorage, updateStartup:
	default:
		s.Failure = updateStorage
	}
	if s.Pending != nil {
		return s, s.fail(dir, updateStartup)
	}
	return s, nil
}

func (s *updateState) begin(dir string, u *Update) (bool, error) {
	if u == nil || !validUpdateID.MatchString(u.ID) || s.Pending != nil ||
		(s.Current != nil && u.ID == s.Current.ID) {
		return false, nil
	}
	if _, ok := s.Tried[u.ID]; ok {
		return false, nil
	}
	// Even a re-issued directive with a fresh deadline must use a new
	// job ID. Never expire failed IDs when the wall clock changes.
	s.Tried[u.ID] = time.Now().Unix()
	s.Pending = u
	return true, s.save(dir)
}

func (s *updateState) fail(dir string, reason string) error {
	failed := s.Pending
	next := *s
	next.FailureID, next.Failure = failed.ID, reason
	next.Pending = nil
	// Free a failed image before recording rollback on a full disk.
	if s.Current == nil || failed.ID != s.Current.ID {
		_ = os.Remove(workerPath(dir, failed))
	}
	if err := next.save(dir); err != nil {
		return err
	}
	*s = next
	return nil
}

func (s *updateState) confirm(dir string) error {
	if s.Pending == nil && s.FailureID == "" {
		return nil
	}
	old := s.Current
	next := *s
	if s.Pending != nil {
		next.Current, next.Pending = s.Pending, nil
	}
	next.FailureID, next.Failure = "", ""
	if err := next.save(dir); err != nil {
		return err
	}
	*s = next
	if old != nil && old != s.Current {
		_ = os.Remove(workerPath(dir, old))
	}
	return nil
}
