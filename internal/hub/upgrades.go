package hub

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"zefir/internal/agent"
)

// Only upgradeJob is persisted. An SSH password or key must never be copied here.
type upgradeJob struct {
	ID, From, Version, Arch, Boot, Phase, Message, Signature string
	At, Expires                                              int64
}
type agentView struct {
	Target    string `json:"target"`
	Method    string `json:"method,omitempty"`
	Available bool   `json:"available"`
	Blocked   string `json:"blocked,omitempty"`
	Busy      bool   `json:"busy"`
	Phase     string `json:"phase,omitempty"`
	Message   string `json:"message,omitempty"`
	At        int64  `json:"at,omitempty"`
}

func busyAgent(n *machine) bool {
	if n == nil || n.Upgrade == nil {
		return false
	}
	switch n.Upgrade.Phase {
	case "preparing", "ssh", "queued", "applying":
		return true
	}
	return false
}
func (h *Hub) agentView(n *machine) agentView {
	target := h.Version
	if newer(h.d.Release.Latest, target) {
		target = h.d.Release.Latest
	}
	a := agentView{Target: target, Busy: busyAgent(n)}
	if j := n.Upgrade; j != nil {
		a.Message, a.Phase, a.At = j.Message, j.Phase, j.At
		if a.Busy {
			a.Target = j.Version
			return a
		}
	}
	r := n.Report
	if !newer(target, r.Version) {
		return a
	}
	a.Available = true
	switch {
	case r.CanUpdate:
		a.Method = "https"
	case r.Version == "v0.1.0":
		a.Method = "ssh"
	default:
		a.Blocked = "Агент не поддерживает обновление по HTTPS"
	}
	switch {
	case n.Last == 0 || now()-n.Last >= 3*int64(h.d.Settings.Interval):
		a.Blocked = "Нет связи с агентом"
	case n.Job != nil || h.inPlan(n.ID):
		a.Blocked = "Идёт перезагрузка VPS"
	case h.updating || h.switching:
		a.Blocked = "Дождитесь завершения операции с версией панели"
	case r.Arch != "amd64" && r.Arch != "arm64":
		a.Blocked = "Неизвестная архитектура"
	case !h.Demo && (!repoOK.MatchString(h.Repo) || !h.trustedAgentKey()):
		a.Blocked = "Проверьте ZEFIR_REPO и ZEFIR_PUBLIC_KEY"
	}
	return a
}
func (h *Hub) upgradeStatus(n *machine, phase, msg string) {
	j := n.Upgrade
	j.Phase, j.Message, j.At = phase, msg, now()
	h.audit(fmt.Sprintf("%s · агент %s → %s · %s", n.Name, j.From, j.Version, msg))
}

// Called by the owner-only dispatcher with h.mu held. The caller must name
// exactly the version they confirmed, even if a newer release has appeared.
func (h *Hub) startUpgrade(n *machine, v string, chat int64, data json.RawMessage) (json.RawMessage, error) {
	if n == nil {
		return nil, missing
	}
	a := h.agentView(n)
	if a.Busy {
		return nil, errors.New("агент уже обновляется")
	}
	if !a.Available || v != a.Target || n.Token == "" {
		return nil, errors.New("список версий изменился. Обновите страницу")
	}
	if a.Blocked != "" {
		return nil, errors.New(a.Blocked)
	}
	var req sshInput
	legacy := a.Method == "ssh"
	if legacy {
		if chat != 0 {
			return nil, errors.New("для первого обновления откройте карточку VPS в Mini App")
		}
		if h.Demo {
			return nil, errors.New("в демо подключение по SSH отключено")
		}
		if json.Unmarshal(data, &req) != nil || normalizeSSH(&req) != nil || req.Fingerprint == "" ||
			(req.Password == "") == (req.PrivateKey == "") || req.Password != "" && req.Username != "root" {
			return nil, bad
		}
		select {
		case h.sshLimit <- struct{}{}:
		default:
			return nil, errors.New("уже идут две установки по SSH")
		}
	}
	j := &upgradeJob{ID: token(), From: n.Report.Version, Version: v, Arch: n.Report.Arch, Boot: n.Report.BootID, Expires: now() + 300}
	n.Upgrade = j
	h.upgradeStatus(n, "preparing", "Проверяем подпись сборки для "+j.Arch)
	if h.Demo {
		n.Report.Version = v
		h.upgradeStatus(n, "done", "Демо · агент обновлён")
	} else {
		go h.prepareUpgrade(n, j, legacy, req)
	}
	h.persist()
	return bytesOf(M{"status": j.Message}), nil
}
func (h *Hub) prepareUpgrade(n *machine, j *upgradeJob, legacy bool, req sshInput) {
	if legacy {
		defer func() { <-h.sshLimit }()
	}
	ctx, cancel := context.WithTimeout(h.ctx, 260*time.Second)
	defer cancel()
	binary, sig, err := h.signedAgent(ctx, j.Arch, j.Version)
	h.mu.Lock()
	defer h.mu.Unlock()
	if n.Upgrade != j || !busyAgent(n) {
		return
	}
	defer h.persist()
	if err != nil {
		h.upgradeStatus(n, "failed", err.Error())
		return
	}
	if n.Report.BootID != j.Boot || n.Report.Version != j.From || n.Report.Arch != j.Arch || now()-n.Last >= 3*int64(h.d.Settings.Interval) {
		h.upgradeStatus(n, "failed", "Состояние VPS изменилось. Повторите после свежего отчёта.")
		return
	}
	if !legacy {
		j.Signature = base64.StdEncoding.EncodeToString(sig)
		j.Expires = now() + 180
		h.upgradeStatus(n, "queued", "Подпись проверена. Ожидаем подключения агента")
		return
	}
	h.upgradeStatus(n, "ssh", "Проверяем VPS и заменяем агент через SSH")
	h.persist()
	id := n.ID
	h.mu.Unlock()
	err = upgradeViaSSH(ctx, req, id, j.Arch, j.Version, binary, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return n.Upgrade == j && j.Phase == "ssh" && n.Report.BootID == j.Boot && n.Report.Version == j.Version && n.Report.Arch == j.Arch && n.Report.CanUpdate
	})
	h.mu.Lock()
	if n.Upgrade != j || !busyAgent(n) {
		return
	}
	if err != nil {
		h.upgradeStatus(n, "failed", err.Error())
		return
	}
	h.upgradeStatus(n, "done", "Агент обновлён через SSH. Следующие обновления доступны по HTTPS.")
}

func (h *Hub) agentDirective(n *machine, r agent.Report, poll bool, out *agent.Directive, t int64) {
	j := n.Upgrade
	if j.Phase != "queued" && j.Phase != "applying" {
		return
	}
	switch {
	case t >= j.Expires:
		return
	case poll: // Poll messages contain no agent version.
	case r.UpdateID == j.ID && r.UpdateError != "":
		h.upgradeStatus(n, "failed", "Агент не смог применить обновление. Проверьте журнал службы на VPS.")
		return
	case r.Version == j.Version && r.Arch == j.Arch && r.UpdateID == j.ID && r.CanUpdate:
		h.upgradeStatus(n, "done", "Новая версия запущена. Метрики получены.")
		return
	case r.Version != j.From || r.Arch != j.Arch || r.BootID != j.Boot || !r.CanUpdate:
		h.upgradeStatus(n, "failed", "Состояние агента изменилось. Проверьте установленную версию.")
		return
	}
	if j.Phase == "queued" && r.BootID == j.Boot && j.Expires-t >= 30 {
		out.Update = &agent.Update{ID: j.ID, Version: j.Version, Signature: j.Signature, Expires: j.Expires}
	}
}

func (h *Hub) downloadAgent(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || key == "" || h.Demo || r.Method != "GET" {
		reply(w, nil, denied)
		return
	}
	h.mu.Lock()
	var target *machine
	for _, n := range h.d.Machines {
		if n.Token == hash(key) && busyAgent(n) && n.Upgrade.ID == r.PathValue("id") && n.Upgrade.Phase == "queued" && now() < n.Upgrade.Expires {
			target = n
			break
		}
	}
	if target == nil {
		h.mu.Unlock()
		reply(w, nil, denied)
		return
	}
	j := target.Upgrade
	arch, v, sig := j.Arch, j.Version, j.Signature
	h.mu.Unlock()
	binary, signature, err := h.signedAgent(r.Context(), arch, v)
	h.mu.Lock()
	if target.Upgrade != j || j.Phase != "queued" || now() >= j.Expires {
		h.mu.Unlock()
		reply(w, nil, denied)
		return
	}
	if err != nil || sig != base64.StdEncoding.EncodeToString(signature) {
		h.upgradeStatus(target, "failed", "Ошибка проверки файла перед передачей агенту.")
		h.persist()
		h.mu.Unlock()
		reply(w, nil, denied)
		return
	}
	h.upgradeStatus(target, "applying", "Сборка передана. Ожидаем отчёт новой версии")
	h.persist()
	h.mu.Unlock()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(len(binary)))
	_, _ = w.Write(binary)
}

func (h *Hub) trustedAgentKey() bool {
	key, err := base64.StdEncoding.DecodeString(h.PublicKey)
	return err == nil && len(key) == ed25519.PublicKeySize
}

// Only the configured release repository and known asset names may supply
// executables. Re-verify the cached bytes against the exact platform and tag.
func (h *Hub) signedAgent(ctx context.Context, arch, v string) ([]byte, []byte, error) {
	if h.Demo || (arch != "amd64" && arch != "arm64") || !tagOK.MatchString(v) || !h.trustedAgentKey() || !repoOK.MatchString(h.Repo) {
		return nil, nil, bad
	}
	h.artifacts.Lock()
	defer h.artifacts.Unlock()
	key, _ := base64.StdEncoding.DecodeString(h.PublicKey)
	name := "zefir-agent-linux-" + arch
	folder := filepath.Join(h.Data, "agents", v)
	path := filepath.Join(folder, name)
	const maxSize = 64 << 20
	verify := func(b, sig []byte) bool {
		if len(b) == 0 || len(b) > maxSize {
			return false
		}
		msg := fmt.Sprintf("%s\n%s\n%x", name, v, sha256.Sum256(b))
		return ed25519.Verify(key, []byte(msg), sig)
	}
	b, _ := os.ReadFile(path)
	sig, _ := os.ReadFile(path + ".sig")
	if !verify(b, sig) {
		root := "https://github.com/" + h.Repo + "/releases/download/" + v + "/" + name
		var err error
		if sig, err = get(ctx, root+".sig", 512); err != nil {
			return nil, nil, fmt.Errorf("Подпись агента недоступна. %w", err)
		}
		if b, err = get(ctx, root, maxSize); err != nil {
			return nil, nil, err
		}
		if !verify(b, sig) {
			return nil, nil, errors.New("подпись агента недействительна. Установка отменена")
		}
		if os.MkdirAll(folder, 0700) != nil || atomicFile(path, b, 0600) != nil || atomicFile(path+".sig", sig, 0600) != nil {
			return nil, nil, errors.New("не удалось сохранить проверенную сборку")
		}
	}
	if v == h.Version {
		h.agentPaths.Store(arch, path)
	}
	return b, sig, nil
}

func (h *Hub) prepareAgentInstallers(ctx context.Context) {
	if h.Demo || !h.trustedAgentKey() || !tagOK.MatchString(h.Version) {
		return
	}
	version, _ := os.ReadFile(filepath.Join(h.Assets, "agent-version"))
	if strings.TrimSpace(string(version)) == h.Version {
		return
	}
	// The bootstrap service has read-only access to /opt. Old installations
	// keep their original binaries there when the panel version changes.
	for _, arch := range []string{"amd64", "arm64"} {
		if _, _, err := h.signedAgent(ctx, arch, h.Version); err != nil {
			h.mu.Lock()
			h.audit("Не удалось обновить установщик агента " + arch + " · " + err.Error())
			h.mu.Unlock()
		}
	}
}
