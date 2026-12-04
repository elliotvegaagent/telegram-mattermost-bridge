// Package control owns authenticated route changes and the lifecycle of a
// delivery generation. A generation is always joined before its catalog changes.
package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
)

type CheckResult struct {
	Mattermost string `json:"mattermost"`
	Peer       string `json:"peer"`
}
type Change struct {
	Revision   int64        `json:"revision"`
	PreviousID string       `json:"previous_id"`
	Route      config.Route `json:"route"`
}
type View struct {
	storage.RouteCatalog
	Platforms []string `json:"platforms"`
	State     string   `json:"state"`
}
type Runner func(context.Context, []config.Route, func(http.Handler)) error
type Checker func(context.Context, config.Route) (CheckResult, error)
type request struct {
	change Change
	reply  chan response
}
type response struct {
	view View
	err  error
}
type Manager struct {
	emojiHandler http.Handler
	store        *storage.Store
	token        string
	runner       Runner
	check        Checker
	platforms    []string
	mu           sync.RWMutex
	view         View
	health       http.Handler
	requests     chan request
}

func New(ctx context.Context, s *storage.Store, seed []config.Route, token string, run Runner, check Checker) (*Manager, error) {
	if len(token) < 32 {
		return nil, fmt.Errorf("control token must contain at least 32 characters")
	}
	c, err := s.LoadRoutes(ctx, seed)
	if err != nil {
		return nil, err
	}
	platforms := []string{}
	seen := map[string]bool{}
	for _, r := range seed {
		p := string(r.Peer())
		if !seen[p] {
			platforms = append(platforms, p)
			seen[p] = true
		}
	}
	for _, r := range c.Routes {
		if !seen[string(r.Peer())] {
			return nil, fmt.Errorf("catalog platform is not configured")
		}
	}
	return &Manager{store: s, token: token, runner: run, check: check, platforms: platforms, view: View{RouteCatalog: c, Platforms: platforms, State: "starting"}, requests: make(chan request)}, nil
}
func (m *Manager) snapshot() View {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v := m.view
	v.Routes = append([]config.Route(nil), v.Routes...)
	return v
}
func (m *Manager) setState(state string)  { m.mu.Lock(); m.view.State = state; m.mu.Unlock() }
func (m *Manager) publish(h http.Handler) { m.mu.Lock(); m.health = h; m.mu.Unlock() }
func (m *Manager) Run(ctx context.Context) error {
	var cancel context.CancelFunc
	var done chan error
	start := func() {
		child, c := context.WithCancel(ctx)
		cancel = c
		done = make(chan error, 1)
		routes := m.snapshot().Routes
		m.setState("starting")
		m.publish(nil)
		go func() { done <- m.runner(child, routes, m.publish) }()
		m.setState("running")
	}
	stop := func() error {
		if done == nil {
			return nil
		}
		cancel()
		select {
		case <-done:
			done = nil
			return nil
		case <-time.After(35 * time.Second):
			return fmt.Errorf("delivery generation did not stop")
		}
	}
	start()
	defer func() {
		if cancel != nil {
			cancel()
		}
	}()
	retry := time.NewTimer(time.Hour)
	defer retry.Stop()
	retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return stop()
		case <-done:
			done = nil
			m.setState("reconnecting")
			m.publish(nil)
			retry.Reset(5 * time.Second)
		case <-retry.C:
			if done == nil {
				start()
			}
		case req := <-m.requests:
			current := m.snapshot()
			routes, changed, err := Prepare(current, req.change, time.Now().UnixMilli())
			if err != nil {
				req.reply <- response{err: err}
				continue
			}
			m.setState("applying")
			if err = stop(); err != nil {
				req.reply <- response{err: err}
				return err
			}
			applyCtx, finish := context.WithTimeout(ctx, 10*time.Second)
			saved, err := m.store.SaveRoutes(applyCtx, current.Revision, routes, req.change.PreviousID, changed)
			finish()
			if err == nil {
				m.mu.Lock()
				m.view.RouteCatalog = saved
				m.mu.Unlock()
			}
			start()
			req.reply <- response{view: m.snapshot(), err: err}
		}
	}
}

// A destination change creates a fresh route identity. Old links remain valid
// only in the retired namespace; offsets of other routes are never reset.
func Prepare(current View, change Change, now int64) ([]config.Route, config.Route, error) {
	if change.Revision != current.Revision {
		return nil, config.Route{}, storage.ErrRouteConflict
	}
	r := change.Route
	allowed := false
	for _, p := range current.Platforms {
		allowed = allowed || p == string(r.Peer())
	}
	if !allowed {
		return nil, r, fmt.Errorf("platform is not enabled on this bridge")
	}
	index := -1
	for i, old := range current.Routes {
		if old.ID == change.PreviousID {
			index = i
			break
		}
	}
	if change.PreviousID != "" && index < 0 {
		return nil, r, storage.ErrRouteConflict
	}
	r.ID = ""
	r.StartAtMS = 0
	if index >= 0 {
		old := current.Routes[index]
		if old.Peer() != r.Peer() {
			return nil, r, fmt.Errorf("cannot change the platform of an existing route")
		}
		if old.MMChannelID == strings.TrimSpace(r.MMChannelID) && old.PeerRoom() == r.PeerRoom() {
			r.ID = old.ID
			r.StartAtMS = old.StartAtMS
		}
	}
	if r.ID == "" {
		var id [12]byte
		if _, err := rand.Read(id[:]); err != nil {
			return nil, r, err
		}
		r.ID = "route-" + hex.EncodeToString(id[:])
		r.StartAtMS = now
	}
	routes := append([]config.Route(nil), current.Routes...)
	if index < 0 {
		routes = append(routes, r)
	} else {
		routes[index] = r
	}
	normalized, err := config.ValidateRoutes(routes)
	if err != nil {
		return nil, r, err
	}
	for _, n := range normalized {
		if n.ID == r.ID {
			r = n
		}
	}
	return normalized, r, nil
}

func (m *Manager) SetEmojiHandler(h http.Handler) { m.emojiHandler = h }
func (m *Manager) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { JSON(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		m.mu.RLock()
		h := m.health
		m.mu.RUnlock()
		if h == nil {
			JSON(w, 503, map[string]string{"status": "degraded"})
			return
		}
		h.ServeHTTP(w, r)
	})
	protected := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+m.token)) != 1 {
				JSON(w, 401, map[string]string{"error": "unauthorized"})
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			fn(w, r)
		}
	}
	if m.emojiHandler != nil {
		mux.HandleFunc("/control/emojis", protected(m.emojiHandler.ServeHTTP))
		mux.HandleFunc("/control/emojis/", protected(m.emojiHandler.ServeHTTP))
	}
	mux.HandleFunc("GET /control/routes", protected(func(w http.ResponseWriter, r *http.Request) { JSON(w, 200, m.snapshot()) }))
	mux.HandleFunc("POST /control/check", protected(func(w http.ResponseWriter, r *http.Request) {
		var change Change
		if !Decode(w, r, &change) {
			return
		}
		_, route, err := Prepare(m.snapshot(), change, time.Now().UnixMilli())
		if err != nil {
			Failure(w, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		result, err := m.check(ctx, route)
		if err != nil {
			JSON(w, 422, map[string]string{"error": "Не удалось проверить доступ. Проверьте ID и членство ботов в обоих каналах."})
			return
		}
		JSON(w, 200, result)
	}))
	mux.HandleFunc("POST /control/routes", protected(func(w http.ResponseWriter, r *http.Request) {
		var change Change
		if !Decode(w, r, &change) {
			return
		}
		_, route, err := Prepare(m.snapshot(), change, time.Now().UnixMilli())
		if err != nil {
			Failure(w, err)
			return
		}
		checkCtx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		_, err = m.check(checkCtx, route)
		cancel()
		if err != nil {
			JSON(w, 422, map[string]string{"error": "Доступ не подтверждён. Проверьте ID и членство ботов; настройки не изменены."})
			return
		}
		req := request{change: change, reply: make(chan response, 1)}
		select {
		case m.requests <- req:
		case <-r.Context().Done():
			return
		}
		select {
		case res := <-req.reply:
			if res.err != nil {
				Failure(w, res.err)
			} else {
				JSON(w, 200, res.view)
			}
		case <-r.Context().Done():
			return
		}
	}))
	return mux
}
func Decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		JSON(w, 400, map[string]string{"error": "Некорректный запрос."})
		return false
	}
	return true
}
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func Failure(w http.ResponseWriter, err error) {
	if errors.Is(err, storage.ErrRouteConflict) {
		JSON(w, 409, map[string]string{"error": "Настройки изменились. Обновите список и повторите изменение."})
		return
	}
	if errors.Is(err, storage.ErrRouteBusy) {
		JSON(w, 409, map[string]string{"error": "В этой связке есть незавершённые доставки. Дождитесь обработки очереди перед заменой канала."})
		return
	}
	JSON(w, 400, map[string]string{"error": "Изменение не применено. Проверьте поля и отсутствие повторяющихся каналов."})
}
