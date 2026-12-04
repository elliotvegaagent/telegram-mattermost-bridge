package control

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
)

func fixture(t *testing.T) *storage.Store {
	t.Helper()
	s, e := storage.Open(filepath.Join(t.TempDir(), "db"))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	if e = s.Migrate(context.Background()); e != nil {
		t.Fatal(e)
	}
	return s
}
func seed() []config.Route {
	return []config.Route{{ID: "original", Type: "telegram", MMChannelID: "channel", TGChatID: -100, MMToTGAuthorMode: "name"}}
}
func TestRemapCreatesNamespaceButPresentationKeepsThreads(t *testing.T) {
	view := View{RouteCatalog: storage.RouteCatalog{Revision: 1, Routes: seed()}, Platforms: []string{"telegram"}}
	r := seed()[0]
	r.MMToTGAuthorMode = "hidden"
	_, same, err := Prepare(view, Change{Revision: 1, PreviousID: r.ID, Route: r}, 500)
	if err != nil || same.ID != "original" || same.StartAtMS != 0 {
		t.Fatal(same, err)
	}
	r.MMChannelID = "other"
	_, fresh, err := Prepare(view, Change{Revision: 1, PreviousID: r.ID, Route: r}, 500)
	if err != nil || fresh.ID == "original" || fresh.StartAtMS != 500 {
		t.Fatal(fresh, err)
	}
}
func TestCatalogPreservesOffsetsHistoryAndRejectsBusyRemap(t *testing.T) {
	s := fixture(t)
	ctx := context.Background()
	catalog, err := s.LoadRoutes(ctx, seed())
	if err != nil {
		t.Fatal(err)
	}
	s.SetState(ctx, "telegram_offset", "731")
	s.SetState(ctx, "mattermost_checkpoint_ms:original", "123")
	original := seed()[0]
	original.MMChannelID = "new"
	routes, fresh, err := Prepare(View{RouteCatalog: catalog, Platforms: []string{"telegram"}}, Change{Revision: 1, PreviousID: "original", Route: original}, 500)
	if err != nil {
		t.Fatal(err)
	}
	s.Enqueue(ctx, model.Event{EventID: "pending", RouteID: "original", Platform: model.Mattermost, Target: model.Telegram, Kind: model.Message, MessageID: "old"})
	if _, err = s.SaveRoutes(ctx, 1, routes, "original", fresh); err != storage.ErrRouteBusy {
		t.Fatal("pending work was remapped", err)
	}
	job, _ := s.FetchDueJob(ctx)
	s.CompleteJob(ctx, job.ID, job.EventID)
	if _, err = s.SaveRoutes(ctx, 1, routes, "original", fresh); err != nil {
		t.Fatal(err)
	}
	if offset, _ := s.GetState(ctx, "telegram_offset", ""); offset != "731" {
		t.Fatal("offset reset")
	}
	if checkpoint, _ := s.GetState(ctx, "mattermost_checkpoint_ms:original", ""); checkpoint != "123" {
		t.Fatal("old checkpoint changed")
	}
	again, err := s.LoadRoutes(ctx, seed())
	if err != nil || again.Routes[0].ID != fresh.ID || again.Revision != 2 {
		t.Fatal("env overrode catalog", err)
	}
	if _, err = s.SaveRoutes(ctx, 1, routes, "original", fresh); err != storage.ErrRouteConflict {
		t.Fatal("stale write accepted", err)
	}
}
func TestHTTPChangeJoinsOldGenerationAndRejectsBadAccess(t *testing.T) {
	s := fixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var active, peak atomic.Int32
	runner := func(ctx context.Context, r []config.Route, publish func(http.Handler)) error {
		n := active.Add(1)
		defer active.Add(-1)
		for {
			old := peak.Load()
			if n <= old || peak.CompareAndSwap(old, n) {
				break
			}
		}
		<-ctx.Done()
		return nil
	}
	var rejected atomic.Bool
	manager, err := New(ctx, s, seed(), strings.Repeat("t", 32), runner, func(context.Context, config.Route) (CheckResult, error) {
		if rejected.Load() {
			return CheckResult{}, context.DeadlineExceeded
		}
		return CheckResult{Mattermost: "channel", Peer: "group"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- manager.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	server := httptest.NewServer(manager.Handler())
	defer server.Close()
	submit := func(auth string) int {
		change := Change{Revision: manager.snapshot().Revision, PreviousID: "original", Route: seed()[0]}
		change.Route.Name = "Renamed"
		raw, _ := json.Marshal(change)
		req, _ := http.NewRequest("POST", server.URL+"/control/routes", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", auth)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	if code := submit(""); code != 401 {
		t.Fatal(code)
	}
	rejected.Store(true)
	if code := submit("Bearer " + strings.Repeat("t", 32)); code != 422 {
		t.Fatal(code)
	}
	if manager.snapshot().Revision != 1 {
		t.Fatal("failed check changed catalog")
	}
	rejected.Store(false)
	if code := submit("Bearer " + strings.Repeat("t", 32)); code != 200 {
		t.Fatal(code)
	}
	if manager.snapshot().Revision != 2 {
		t.Fatal("save failed")
	}
	time.Sleep(10 * time.Millisecond)
	if peak.Load() > 1 {
		t.Fatal("two delivery generations overlapped")
	}
}

func TestEmojiExtensionRequiresControlCredential(t *testing.T) {
	m, err := New(context.Background(), fixture(t), seed(), strings.Repeat("t", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	m.SetEmojiHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(204) }))
	for _, path := range []string{"/control/emojis", "/control/emojis/import", "/control/emojis/image"} {
		for _, auth := range []bool{false, true} {
			r := httptest.NewRequest("GET", path, nil)
			if auth {
				r.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
			}
			w := httptest.NewRecorder()
			m.Handler().ServeHTTP(w, r)
			want := 401
			if auth {
				want = 204
			}
			if w.Code != want {
				t.Fatal(path, w.Code)
			}
		}
	}
	if calls != 3 {
		t.Fatal("unauthorized emoji handler call")
	}
}
