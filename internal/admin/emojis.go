package admin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/control"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/emojibridge"
)

func (p *Panel) emojiBackend(id string) *Backend {
	for i := range p.backends {
		if p.backends[i].ID == id {
			return &p.backends[i]
		}
	}
	return nil
}
func (p *Panel) emojiProxy(w http.ResponseWriter, r *http.Request) {
	backend := r.URL.Query().Get("backend")
	path := "/control/emojis"
	var body []byte
	if r.Method == "POST" {
		origin, err := url.Parse(r.Header.Get("Origin"))
		if err != nil || origin.Host != r.Host || (origin.Scheme != "http" && origin.Scheme != "https") || r.Header.Get("X-Bridge-Request") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			control.JSON(w, 403, map[string]string{"error": "Запрос должен быть отправлен из панели управления."})
			return
		}
		var req struct {
			Backend string `json:"backend"`
			emojibridge.Request
		}
		if !control.Decode(w, r, &req) {
			return
		}
		backend = req.Backend
		body, _ = json.Marshal(req.Request)
		if r.URL.Path == "/api/emojis/import" {
			path += "/import"
		} else {
			path += "/plan"
		}
	}
	b := p.emojiBackend(backend)
	if b == nil {
		control.JSON(w, 400, map[string]string{"error": "Выберите Rocket.Chat-мост."})
		return
	}
	if r.URL.Path == "/api/emojis/image" {
		path += "/image?" + url.Values{"source": {r.URL.Query().Get("source")}, "name": {r.URL.Query().Get("name")}}.Encode()
		req, err := http.NewRequestWithContext(r.Context(), "GET", b.URL+path, nil)
		if err != nil {
			control.JSON(w, 502, map[string]string{"error": "Недоступен предпросмотр."})
			return
		}
		req.Header.Set("Authorization", "Bearer "+b.token)
		res, err := p.client.Do(req)
		if err != nil {
			control.JSON(w, 502, map[string]string{"error": "Недоступен предпросмотр."})
			return
		}
		defer res.Body.Close()
		mime := res.Header.Get("Content-Type")
		if res.StatusCode != 200 || (mime != "image/png" && mime != "image/gif") {
			control.JSON(w, 422, map[string]string{"error": "Предпросмотр недоступен."})
			return
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
		if err != nil || len(raw) > 1<<20 {
			control.JSON(w, 422, map[string]string{"error": "Изображение слишком большое."})
			return
		}
		w.Header().Set("Content-Type", mime)
		w.Write(raw)
		return
	}
	raw, status, err := p.call(r.Context(), *b, r.Method, path, body)
	if err != nil || status >= 500 {
		control.JSON(w, 502, map[string]string{"error": "Каталог недоступен. Проверьте состояние моста и повторите запрос."})
		return
	}
	var safe any
	if json.Unmarshal(raw, &safe) != nil {
		control.JSON(w, 502, map[string]string{"error": "Не удалось прочитать каталог."})
		return
	}
	control.JSON(w, status, safe)
}
