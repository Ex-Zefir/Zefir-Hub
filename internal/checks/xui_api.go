package checks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// The API token grants administrative access. Only the panel owner can
// choose the destination. Never propagate redirects, proxy settings or raw errors.
type xuiAPI struct{ base, token string }

var xuiClient = &http.Client{
	Timeout:       8 * time.Second,
	Transport:     &http.Transport{MaxResponseHeaderBytes: 64 << 10, DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}
var errXuiFormat = errors.New("Неизвестный ответ API 3x-ui. Проверьте версию и базовый путь панели")

const maxXrayConfig = 32 << 20

func (a xuiAPI) fetch(ctx context.Context) ([]object, error) {
	u, err := url.Parse(a.base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || a.token == "" || strings.ContainsAny(a.token, " \r\n\t") {
		return nil, errors.New("Укажите адрес и API-токен в разделе «Настройки → Интеграции → 3x-ui»")
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && ip.IsLoopback()) {
		return nil, errors.New("Для 3x-ui нужен HTTPS или HTTP на 127.0.0.1 либо [::1]")
	}
	path := strings.TrimRight(u.Path, "/")
	path = strings.TrimSuffix(path, "/panel/api/server/getConfigJson")
	path = strings.TrimSuffix(path, "/panel/api")
	u.Path = path + "/panel/api/server/getConfigJson"
	u.RawPath = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errXuiFormat
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	resp, err := xuiClient.Do(req)
	if err != nil {
		return nil, errors.New("API 3x-ui недоступен. Проверьте адрес, порт и сертификат")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 200:
	case 401, 403:
		return nil, errors.New("3x-ui отклонил API-токен. Проверьте его и права доступа")
	case 404, 405:
		return nil, errors.New("Метод API 3x-ui не найден. Проверьте базовый путь и версию 3x-ui")
	default:
		if resp.StatusCode/100 == 3 {
			return nil, errors.New("3x-ui вернул перенаправление. Укажите прямой адрес API")
		}
		return nil, errors.New("Ошибка HTTP при обращении к API 3x-ui")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxXrayConfig+1))
	if err != nil || len(data) > maxXrayConfig {
		return nil, errors.New("Ошибка чтения ответа 3x-ui или превышен лимит 32 МиБ")
	}
	return decodeXUI(data)
}

// Decode only outbounds from the running configuration. Never retain
// unrelated inbounds, client lists or the server's diagnostic text.
func decodeXUI(data []byte) ([]object, error) {
	var response struct {
		Success *bool
		Obj     json.RawMessage
	}
	if json.Unmarshal(data, &response) != nil || response.Success == nil {
		return nil, errXuiFormat
	}
	if !*response.Success {
		return nil, errors.New("3x-ui отклонил запрос. Проверьте токен и доступ к конфигурации Xray")
	}
	raw := response.Obj
	if len(raw) > 0 && raw[0] == '"' {
		var str string
		if json.Unmarshal(raw, &str) != nil {
			return nil, errXuiFormat
		}
		raw = []byte(str)
	}
	var doc struct{ Outbounds []object }
	if json.Unmarshal(raw, &doc) != nil || doc.Outbounds == nil {
		return nil, errXuiFormat
	}
	return doc.Outbounds, nil
}
