package mattermost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
)

func TestReconcileReactionsRestoresOfflineAddAndRemoval(t *testing.T) {
	ctx := context.Background()
	s, err := storage.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	s.AddPeerLink(ctx, model.PeerLink{RouteID: "rc", PeerPlatform: model.RocketChat, MMPostID: "post", MMRootID: "post", PeerMessageID: "copy", PeerRootID: "copy", Origin: model.Mattermost})
	var reactions []Reaction
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/posts/post":
			json.NewEncoder(w).Encode(Post{ID: "post", ChannelID: "channel"})
		case "/api/v4/posts/post/reactions":
			calls++
			json.NewEncoder(w).Encode(reactions)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := New(srv.Client(), srv.URL, "test", []config.Route{{ID: "rc", Type: "rocketchat", MMChannelID: "channel", RCRoomID: "room"}}, nil, nil, s)
	accept := func(ctx context.Context, e model.Event) (bool, error) {
		e.Target = model.RocketChat
		return s.Enqueue(ctx, e)
	}
	reconcile := func() {
		t.Helper()
		if err := a.ReconcileReactions(ctx, "bot", accept); err != nil {
			t.Fatal(err)
		}
	}
	checkJob := func(want int) {
		t.Helper()
		j, err := s.FetchDueJob(ctx)
		if err != nil || j == nil {
			t.Fatal("missing reaction delivery", err)
		}
		e, _ := s.GetEvent(ctx, j.EventID)
		if e.Kind != model.Reactions || len(e.ReactionSnapshot) != want {
			t.Fatalf("unexpected snapshot %+v", e)
		}
		s.CompleteJob(ctx, j.ID, j.EventID)
	}
	reconcile()
	checkJob(0)
	reactions = []Reaction{{PostID: "post", UserID: "person", EmojiName: "+1"}, {PostID: "post", UserID: "bot", EmojiName: "heart"}}
	reconcile()
	checkJob(1)
	reconcile()
	if j, _ := s.FetchDueJob(ctx); j != nil {
		t.Fatal("unchanged state duplicated")
	}
	reactions = nil
	reconcile()
	checkJob(0)
	if calls != 4 {
		t.Fatal("reconciliation did not query source state")
	}
}
func TestRecoveryExcludesHistoryBeforeInitialization(t *testing.T) {
	ctx := context.Background()
	s, err := storage.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Migrate(ctx)
	s.SetState(ctx, "rocketchat_start_ms:rc", "100")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"id":"human","username":"alice"}`) }))
	defer srv.Close()
	a := New(srv.Client(), srv.URL, "test", []config.Route{{ID: "rc", Type: "rocketchat", MMChannelID: "channel", RCRoomID: "room"}}, nil, nil, s)
	e, err := a.EventFromPost(ctx, Post{ID: "old", UserID: "human", ChannelID: "channel", CreateAt: 50, EditAt: 200}, model.Edit, "bot")
	if err != nil || e.Kind != model.Ignored {
		t.Fatal("old history imported", e, err)
	}
}

func TestReactionScanIsBoundedAndResumesFromCursor(t *testing.T) {
	ctx := context.Background()
	s, err := storage.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Migrate(ctx)
	for i := 0; i < 55; i++ {
		id := fmt.Sprintf("p%03d", i)
		s.AddPeerLink(ctx, model.PeerLink{RouteID: "rc", PeerPlatform: model.RocketChat, MMPostID: id, MMRootID: id, PeerMessageID: id, PeerRootID: id, Origin: model.Mattermost})
	}
	count := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/reactions") {
			count++
			fmt.Fprint(w, `[]`)
		} else {
			json.NewEncoder(w).Encode(Post{ID: path.Base(r.URL.Path), ChannelID: "channel"})
		}
	}))
	defer srv.Close()
	newAdapter := func() *Adapter {
		return New(srv.Client(), srv.URL, "test", []config.Route{{ID: "rc", Type: "rocketchat", MMChannelID: "channel", RCRoomID: "room"}}, nil, nil, s)
	}
	accept := func(ctx context.Context, e model.Event) (bool, error) {
		e.Target = model.RocketChat
		return s.Enqueue(ctx, e)
	}
	if err = newAdapter().ReconcileReactions(ctx, "bot", accept); err != nil {
		t.Fatal(err)
	}
	if count != 50 {
		t.Fatal("unbounded scan", count)
	}
	if err = newAdapter().ReconcileReactions(ctx, "bot", accept); err != nil {
		t.Fatal(err)
	}
	if count != 55 {
		t.Fatal("cursor not resumed across adapter restart", count)
	}
}
func TestPostRecoveryHasIndependentWatermarkAndRetriesFailedReceipt(t *testing.T) {
	ctx := context.Background()
	s, err := storage.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Migrate(ctx)
	s.SetState(ctx, "rocketchat_start_ms:rc", "1000")
	s.SetState(ctx, "mattermost_checkpoint_ms:rc", "9999999999")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v4/channels/") {
			if r.URL.Query().Get("since") != "0" {
				t.Error("socket watermark skipped REST gap")
			}
			json.NewEncoder(w).Encode(map[string]any{"posts": map[string]Post{"p": {ID: "p", ChannelID: "channel", UserID: "person", CreateAt: 1001, EditAt: 2000, UpdateAt: 2000, Message: "edited offline"}}})
		} else {
			json.NewEncoder(w).Encode(User{ID: "person", Username: "alice"})
		}
	}))
	defer srv.Close()
	a := New(srv.Client(), srv.URL, "test", []config.Route{{ID: "rc", Type: "rocketchat", MMChannelID: "channel", RCRoomID: "room"}}, nil, nil, s)
	if err = a.ReconcilePosts(ctx, "bot", func(context.Context, model.Event) (bool, error) { return false, fmt.Errorf("disk fault") }); err == nil {
		t.Fatal("failed receipt swallowed")
	}
	if v, _ := s.GetState(ctx, "mattermost_rest_checkpoint_ms:rc", ""); v != "" {
		t.Fatal("advanced before durable receipt")
	}
	if err = a.ReconcilePosts(ctx, "bot", func(ctx context.Context, e model.Event) (bool, error) {
		e.Target = model.RocketChat
		return s.Enqueue(ctx, e)
	}); err != nil {
		t.Fatal(err)
	}
	j, err := s.FetchDueJob(ctx)
	if err != nil || j == nil {
		t.Fatal(err)
	}
	e, _ := s.GetEvent(ctx, j.EventID)
	if e.Kind != model.Message || e.Text != "edited offline" {
		t.Fatal("offline creation lost", e)
	}
}

func TestReactionOnVisibleCopyPreservesCreationDependency(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/reactions") {
			fmt.Fprint(w, `[{"user_id":"human","emoji_name":"+1"}]`)
			return
		}
		json.NewEncoder(w).Encode(Post{ID: "copy", ChannelID: "channel", UserID: "bot", Props: map[string]any{"bridge_route_id": "rc", "bridge_event_id": "creation"}})
	}))
	defer srv.Close()
	a := New(srv.Client(), srv.URL, "test", []config.Route{{ID: "rc", Type: "rocketchat", MMChannelID: "channel", RCRoomID: "room"}}, nil, nil)
	var event model.Event
	if err := a.reconcilePostReactions(context.Background(), "rc", "copy", "bot", func(_ context.Context, e model.Event) (bool, error) { event = e; return true, nil }); err != nil {
		t.Fatal(err)
	}
	if event.DependencyEventID != "creation" {
		t.Fatal("missing creation dependency")
	}
}
