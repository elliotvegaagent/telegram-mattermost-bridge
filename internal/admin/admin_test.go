package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/control"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
)

func TestPanelAuthenticatesAndRejectsCrossOriginAndCrossBridgeDuplicates(t *testing.T) {
	var mu sync.Mutex
	writes := 0
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("t", 32) {
			t.Error("control credential missing")
		}
		if r.Method == "POST" {
			mu.Lock()
			writes++
			mu.Unlock()
			control.JSON(w, 200, map[string]string{"status": "ok"})
			return
		}
		if r.URL.Path == "/readyz" {
			control.JSON(w, 200, map[string]string{"status": "ready"})
			return
		}
		control.JSON(w, 200, control.View{RouteCatalog: storage.RouteCatalog{Revision: 1, Routes: []config.Route{{ID: "existing", MMChannelID: "occupied", TGChatID: -100}}}, Platforms: []string{"telegram"}, State: "running"})
	}))
	defer source.Close()
	secret := filepath.Join(t.TempDir(), "token")
	os.WriteFile(secret, []byte(strings.Repeat("t", 32)), 0600)
	panel, err := New([]Backend{{ID: "tg", Name: "Telegram", URL: source.URL, TokenFile: secret}}, strings.Repeat("p", 32))
	if err != nil {
		t.Fatal(err)
	}
	h := panel.Handler()
	request := func(path, method, origin, channel string, auth bool) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(panelRequest{Backend: "tg", Change: control.Change{Revision: 1, Route: config.Route{Type: "telegram", MMChannelID: channel, TGChatID: -200}}})
		r := httptest.NewRequest(method, "http://localhost:8082"+path, strings.NewReader(string(payload)))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Bridge-Request", "1")
		if auth {
			r.SetBasicAuth("admin", strings.Repeat("p", 32))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := request("/api/state", "GET", "", "", false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := request("/api/routes", "POST", "https://evil.example", "fresh", true); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := request("/api/routes", "POST", "http://localhost:8082", "occupied", true); w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request("/api/routes", "POST", "http://localhost:8082", "fresh", true); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if writes != 1 {
		t.Fatal("invalid request reached worker", writes)
	}
	state := panel.state(context.Background())
	raw, _ := json.Marshal(state)
	if strings.Contains(string(raw), strings.Repeat("t", 32)) || strings.Contains(string(raw), secret) {
		t.Fatal("credential leaked")
	}
	if w := request("/", "GET", "", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), "Связки каналов") {
		t.Fatal("UI unavailable")
	}
}

func TestUnavailableBridgeBlocksChangesToOtherBridge(t *testing.T) {
	var writes atomic.Int32
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte(strings.Repeat("t", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			writes.Add(1)
		}
		control.JSON(w, 200, control.View{RouteCatalog: storage.RouteCatalog{Revision: 1, Routes: []config.Route{{ID: "tg", MMChannelID: "occupied", TGChatID: -100}}}, Platforms: []string{"telegram"}})
	}))
	defer worker.Close()
	offline := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "unavailable", 503) }))
	defer offline.Close()
	p, err := New([]Backend{{ID: "tg", URL: worker.URL, TokenFile: token}, {ID: "rc", URL: offline.URL, TokenFile: token}}, strings.Repeat("p", 32))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(panelRequest{Backend: "tg", Change: control.Change{Revision: 1, Route: config.Route{Type: "telegram", MMChannelID: "fresh", TGChatID: -200}}})
	r := httptest.NewRequest("POST", "http://localhost:8082/api/routes", strings.NewReader(string(raw)))
	r.SetBasicAuth("admin", strings.Repeat("p", 32))
	r.Header.Set("Origin", "http://localhost:8082")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Bridge-Request", "1")
	w := httptest.NewRecorder()
	p.Handler().ServeHTTP(w, r)
	if w.Code != 503 || writes.Load() != 0 {
		t.Fatalf("unavailable peer allowed a write: status=%d writes=%d", w.Code, writes.Load())
	}
}
