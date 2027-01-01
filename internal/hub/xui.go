package hub

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"zefir/internal/checks"
)

// Keep the secret outside hub.db, snapshots, logs and Telegram payloads.
type xuiSettings struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

func envXUI() xuiSettings {
	return xuiSettings{strings.TrimSpace(os.Getenv("ZEFIR_XUI_URL")), strings.TrimSpace(os.Getenv("ZEFIR_XUI_TOKEN"))}
}
func (h *Hub) xuiFile() string { return filepath.Join(h.Data, "3x-ui.json") }
func (h *Hub) loadXUI() error {
	if h.Demo {
		return nil
	}
	data, err := os.ReadFile(h.xuiFile())
	if os.IsNotExist(err) {
		h.xui = envXUI()
		return nil
	}
	if err != nil || json.Unmarshal(data, &h.xui) != nil {
		return errors.New("не удалось прочитать настройки подключения 3x-ui")
	}
	h.xuiSaved = true
	return nil
}
func (h *Hub) xraySources() []checks.XraySource {
	return checks.XraySources(h.xui.URL, h.xui.Token, h.xuiRevision)
}
func (h *Hub) poolSources() []checks.XraySource {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.xraySources()
}

// Called with h.mu held. Never send the saved token to a different address.
func (h *Hub) manageXUI(ctx context.Context, action string, data json.RawMessage) (json.RawMessage, error) {
	if action == "xuiSettings" {
		return bytesOf(M{"url": h.xui.URL, "hasToken": h.xui.Token != "", "saved": h.xuiSaved, "revision": h.xuiRevision}), nil
	}
	var p struct {
		xuiSettings
		Revision uint64 `json:"revision"`
	}
	if json.Unmarshal(data, &p) != nil {
		return nil, bad
	}
	conflict := errors.New("Настройки изменились. Откройте подключение заново")
	if p.Revision != h.xuiRevision {
		return nil, conflict
	}
	if action == "xuiReset" {
		if !h.xuiSaved {
			return nil, bad
		}
		if err := os.Remove(h.xuiFile()); err != nil && !os.IsNotExist(err) {
			return nil, errors.New("Не удалось сбросить настройки 3x-ui")
		}
		h.xui = envXUI()
		h.xuiSaved = false
		h.xuiRevision++
		h.xray.Changed()
		return bytesOf(M{}), nil
	}
	p.URL = strings.TrimSpace(p.URL)
	p.Token = strings.TrimSpace(p.Token)
	if p.Token == "" {
		if p.URL != h.xui.URL || h.xui.Token == "" {
			return nil, errors.New("Для этого адреса введите API-токен 3x-ui")
		}
		p.Token = h.xui.Token
	}
	if p.URL == "" || len(p.URL) > 2048 || len(p.Token) > 4096 {
		return nil, bad
	}
	source := checks.XraySources(p.URL, p.Token, 0)[0]
	h.mu.Unlock()
	source.Inspect(ctx)
	h.mu.Lock()
	if p.Revision != h.xuiRevision {
		return nil, conflict
	}
	if !source.Connected {
		return nil, errors.New(source.Note)
	}
	if action == "xuiSave" {
		if err := atomicFile(h.xuiFile(), bytesOf(p.xuiSettings), 0600); err != nil {
			return nil, errors.New("Не удалось сохранить подключение 3x-ui")
		}
		h.xui = p.xuiSettings
		h.xuiSaved = true
		h.xuiRevision++
		h.xray.Changed()
	}
	return bytesOf(M{"total": source.Total, "compatible": len(source.Tags), "note": source.Note}), nil
}
