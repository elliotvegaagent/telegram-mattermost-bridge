// Package admin serves a small control panel for independently deployed bridges.
// It holds control credentials server-side and never mounts the Docker socket.
package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/control"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/health"
)

//go:embed web/*
var assets embed.FS

type Backend struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	TokenFile string `json:"token_file"`
	token     string
}
type backendView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Ready     bool   `json:"ready"`
	control.View
}
type panelRequest struct {
	Backend string         `json:"backend"`
	Change  control.Change `json:"change"`
}
type Panel struct {
	backends []Backend
	password [32]byte
	client   *http.Client
	writes   sync.Mutex
}

func ReadSecret(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read configured credential file")
	}
	value := strings.TrimSpace(string(raw))
	if len(value) < 32 {
		return "", fmt.Errorf("credential must have at least 32 characters")
	}
	return value, nil
}
func New(backends []Backend, password string) (*Panel, error) {
	if len(password) < 32 || len(backends) == 0 {
		return nil, fmt.Errorf("configure panel password and bridge backends")
	}
	seen := map[string]bool{}
	for i := range backends {
		b := &backends[i]
		u, err := url.Parse(b.URL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(b.ID, "/ ") || b.ID == "" || seen[b.ID] {
			return nil, fmt.Errorf("invalid backend configuration")
		}
		seen[b.ID] = true
		b.URL = strings.TrimRight(b.URL, "/")
		b.token, err = ReadSecret(b.TokenFile)
		if err != nil {
			return nil, err
		}
	}
	return &Panel{backends: backends, password: sha256.Sum256([]byte(password)), client: &http.Client{Timeout: 70 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func Run(ctx context.Context) error {
	raw, err := os.ReadFile(os.Getenv("ADMIN_BACKENDS_FILE"))
	if err != nil {
		return fmt.Errorf("read ADMIN_BACKENDS_FILE")
	}
	var backends []Backend
	if err = json.Unmarshal(raw, &backends); err != nil {
		return fmt.Errorf("invalid backend configuration")
	}
	password, err := ReadSecret(os.Getenv("ADMIN_PASSWORD_FILE"))
	if err != nil {
		return err
	}
	p, err := New(backends, password)
	if err != nil {
		return err
	}
	bind := os.Getenv("HTTP_BIND")
	if bind == "" {
		bind = "0.0.0.0:8080"
	}
	return health.RunServer(ctx, bind, p.Handler())
}
func (p *Panel) call(ctx context.Context, b Backend, method, path string, body []byte) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, b.URL+path, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("bridge unavailable")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
	if len(raw) > 8<<20 {
		return nil, 0, fmt.Errorf("control response too large")
	}
	return raw, res.StatusCode, err
}
func (p *Panel) state(ctx context.Context) []backendView {
	result := make([]backendView, len(p.backends))
	var wg sync.WaitGroup
	for i, b := range p.backends {
		wg.Add(1)
		go func(i int, b Backend) {
			defer wg.Done()
			view := backendView{ID: b.ID, Name: b.Name}
			ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			raw, status, err := p.call(ctx, b, "GET", "/control/routes", nil)
			if err == nil && status == 200 && json.Unmarshal(raw, &view.View) == nil {
				view.Available = true
				_, code, err := p.call(ctx, b, "GET", "/readyz", nil)
				view.Ready = err == nil && code == 200
			}
			result[i] = view
		}(i, b)
	}
	wg.Wait()
	return result
}
func (p *Panel) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { control.JSON(w, 200, map[string]string{"status": "ok"}) })
	files, _ := fs.Sub(assets, "web")
	protected := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, pass, ok := r.BasicAuth()
			sum := sha256.Sum256([]byte(pass))
			if !ok || user != "admin" || subtle.ConstantTimeCompare(sum[:], p.password[:]) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="Bridge", charset="UTF-8"`)
				http.Error(w, "Authentication required", 401)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
			next.ServeHTTP(w, r)
		})
	}
	mux.Handle("GET /", protected(http.FileServer(http.FS(files))))
	mux.Handle("GET /api/state", protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { control.JSON(w, 200, p.state(r.Context())) })))
	for _, endpoint := range []string{"GET /api/emojis", "GET /api/emojis/image", "POST /api/emojis/plan", "POST /api/emojis/import"} {
		mux.Handle(endpoint, protected(http.HandlerFunc(p.emojiProxy)))
	}
	for _, path := range []string{"/api/check", "/api/routes"} {
		mux.Handle("POST "+path, protected(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Basic credentials can be cached by a browser: reject cross-origin requests,
			// even when a malicious page knows the local forwarded port.
			origin, err := url.Parse(r.Header.Get("Origin"))
			if err != nil || origin.Host != r.Host || (origin.Scheme != "http" && origin.Scheme != "https") || r.Header.Get("X-Bridge-Request") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				control.JSON(w, 403, map[string]string{"error": "Запрос должен быть отправлен из панели управления."})
				return
			}
			var req panelRequest
			if !control.Decode(w, r, &req) {
				return
			}
			p.writes.Lock()
			defer p.writes.Unlock()
			var selected *Backend
			for i := range p.backends {
				if p.backends[i].ID == req.Backend {
					selected = &p.backends[i]
				}
			}
			if selected == nil {
				control.JSON(w, 400, map[string]string{"error": "Неизвестный мост."})
				return
			}
			views := p.state(r.Context())
			for _, v := range views {
				if !v.Available {
					control.JSON(w, 503, map[string]string{"error": "Один из мостов недоступен. Изменения заблокированы до проверки всех маршрутов."})
					return
				}
				for _, route := range v.Routes {
					if v.ID == req.Backend && route.ID == req.Change.PreviousID {
						continue
					}
					if route.MMChannelID == strings.TrimSpace(req.Change.Route.MMChannelID) {
						control.JSON(w, 409, map[string]string{"error": "Этот Mattermost-канал уже используется в другой связке."})
						return
					}
				}
			}
			raw, err := json.Marshal(req.Change)
			if err != nil {
				control.JSON(w, 400, map[string]string{"error": "Некорректный запрос."})
				return
			}
			destination := "/control/routes"
			if r.URL.Path == "/api/check" {
				destination = "/control/check"
			}
			raw, status, err := p.call(r.Context(), *selected, "POST", destination, raw)
			if err != nil {
				control.JSON(w, 502, map[string]string{"error": "Связь с мостом прервалась. Обновите список перед повтором: изменение могло сохраниться."})
				return
			}
			// Return only our bounded, structured control response; never upstream headers.
			if status >= 500 {
				control.JSON(w, 502, map[string]string{"error": "Ошибка моста. Обновите список и проверьте его состояние."})
				return
			}
			var safe any
			if json.Unmarshal(raw, &safe) != nil {
				control.JSON(w, 502, map[string]string{"error": "Не удалось прочитать ответ моста."})
				return
			}
			control.JSON(w, status, safe)
		})))
	}
	return mux
}
