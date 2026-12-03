package gateway

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/mattermost"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
)

func rcGateway(t *testing.T) (*Gateway, *storage.Store, *fakeAdapter, *fakeAdapter) {
	t.Helper()
	s, err := storage.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err = s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	mm, rc := &fakeAdapter{platform: model.Mattermost}, &fakeAdapter{platform: model.RocketChat}
	g, err := New(s, map[model.Platform]platform.Adapter{model.Mattermost: mm, model.RocketChat: rc}, []config.Route{{ID: "rc", Type: "rocketchat", MMChannelID: "channel", RCRoomID: "room"}}, 1024, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return g, s, mm, rc
}
func TestOfflineEditedMattermostPostIsCreatedThenEdited(t *testing.T) {
	g, s, _, rc := rcGateway(t)
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(mattermost.User{ID: "human", Username: "alice"})
	}))
	defer srv.Close()
	a := mattermost.New(srv.Client(), srv.URL, "test", []config.Route{{ID: "rc", Type: "rocketchat", MMChannelID: "channel", RCRoomID: "room"}}, nil, nil)
	post := mattermost.Post{ID: "m", UserID: "human", ChannelID: "channel", Message: "edited while offline", CreateAt: 100, EditAt: 200, UpdateAt: 200, FileIDs: []string{"f"}, Metadata: mattermost.PostMetadata{Files: []mattermost.FileInfo{{ID: "f", Name: "reply.png", MimeType: "image/png"}}}}
	deliver := func() {
		j, err := s.FetchDueJob(ctx)
		if err != nil || j == nil {
			t.Fatal("missing delivery", err)
		}
		g.deliver(ctx, *j)
	}
	e, err := a.EventFromPost(ctx, post, model.Edit, "bot")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Attachments) != 1 {
		t.Error("first observed edited post lost attachment")
	}
	g.Accept(ctx, e)
	deliver()
	if sends, _, _, _ := rc.counts(); sends != 1 {
		t.Fatal("offline edited post silently dropped")
	}
	if inserted, err := g.Accept(ctx, e); err != nil || inserted {
		t.Fatal("duplicate recovery", err)
	}
	post.Message = "edited again"
	post.UpdateAt = 300
	post.EditAt = 300
	e, err = a.EventFromPost(ctx, post, model.Edit, "bot")
	if err != nil {
		t.Fatal(err)
	}
	g.Accept(ctx, e)
	deliver()
	if sends, edits, _, _ := rc.counts(); sends != 1 || edits != 1 {
		t.Fatalf("sends=%d edits=%d", sends, edits)
	}
}

type slowAdapter struct {
	*fakeAdapter
	entered, release chan struct{}
}

func (a *slowAdapter) Send(ctx context.Context, e model.Event, d model.DeliveryContext, files []model.MaterializedAttachment, warnings []string, completed int, onSent platform.SentCallback, avatar *model.MaterializedAttachment) error {
	if e.MessageID == "slow" {
		close(a.entered)
		select {
		case <-a.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return a.fakeAdapter.Send(ctx, e, d, files, warnings, completed, onSent, avatar)
}
func TestSlowDialogDoesNotStopOtherDialogs(t *testing.T) {
	g, s, _, rc := rcGateway(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &slowAdapter{fakeAdapter: rc, entered: make(chan struct{}), release: make(chan struct{})}
	g.adapters[model.RocketChat] = a
	g.Accept(ctx, model.Event{EventID: "slow", MessageID: "slow", RouteID: "rc", Platform: model.Mattermost, Kind: model.Message})
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-a.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("slow request not started")
	}
	for _, e := range []model.Event{{EventID: "reply", MessageID: "reply", RootID: "slow"}, {EventID: "other", MessageID: "other"}} {
		e.RouteID = "rc"
		e.Platform = model.Mattermost
		e.Kind = model.Message
		g.Accept(ctx, e)
	}
	deadline := time.After(5 * time.Second)
	for {
		status, _ := s.EventStatus(ctx, "other")
		if status == "completed" {
			break
		}
		select {
		case <-deadline:
			t.Fatal("unrelated dialog blocked by slow network request")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if status, _ := s.EventStatus(ctx, "reply"); status == "completed" {
		t.Fatal("reply overtook root")
	}
	close(a.release)
	deadline = time.After(5 * time.Second)
	for {
		status, _ := s.EventStatus(ctx, "reply")
		if status == "completed" {
			break
		}
		select {
		case <-deadline:
			t.Fatal("reply did not resume")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestReplyToVisibleCopyWaitsForLinkCommit(t *testing.T) {
	g, s, mm, rc := rcGateway(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &slowAdapter{fakeAdapter: mm, entered: make(chan struct{}), release: make(chan struct{})}
	g.adapters[model.Mattermost] = a
	g.Accept(ctx, model.Event{EventID: "rc-create", MessageID: "slow", RouteID: "rc", Platform: model.RocketChat, Kind: model.Message})
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-a.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("create not started")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/users/human":
			json.NewEncoder(w).Encode(mattermost.User{ID: "human", Username: "alice"})
		case "/api/v4/posts/mattermost-1":
			json.NewEncoder(w).Encode(mattermost.Post{ID: "mattermost-1", ChannelID: "channel", UserID: "bot", Props: map[string]any{"bridge_route_id": "rc", "bridge_event_id": "rc-create"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	adapter := mattermost.New(srv.Client(), srv.URL, "test", []config.Route{{ID: "rc", Type: "rocketchat", MMChannelID: "channel", RCRoomID: "room"}}, nil, nil)
	e, err := adapter.EventFromPost(ctx, mattermost.Post{ID: "reply", UserID: "human", ChannelID: "channel", RootID: "mattermost-1", Message: "reply before REST response", CreateAt: 100}, model.Message, "bot")
	if err != nil {
		t.Fatal(err)
	}
	if e.DependencyEventID != "rc-create" {
		t.Fatal("visible bridge parent was not recognized")
	}
	g.Accept(ctx, e)
	// The unresolved reply should be retried, never sent as a standalone root.
	deadline := time.After(5 * time.Second)
	for {
		counts, _ := s.Counts(ctx)
		if counts["retry"] > 0 {
			break
		}
		if n, _, _, _ := rc.counts(); n > 0 {
			t.Fatal("reply escaped into separate root")
		}
		select {
		case <-deadline:
			t.Fatal("dependency was not deferred")
		case <-time.After(10 * time.Millisecond):
		}
	}
	close(a.release)
	deadline = time.After(5 * time.Second)
	for {
		if n, _, _, _ := rc.counts(); n > 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("reply did not resume after link")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if rc.contextAt(0).AnchorID != "slow" {
		t.Fatal("wrong recovered thread", rc.contextAt(0))
	}
}

func TestAttachmentBudgetDoesNotOccupyAllWorkers(t *testing.T) {
	g, s, _, rc := rcGateway(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &slowAdapter{fakeAdapter: rc, entered: make(chan struct{}), release: make(chan struct{})}
	g.adapters[model.RocketChat] = a
	file := []model.Attachment{{FileID: "f", FileName: "image.png"}}
	g.Accept(ctx, model.Event{EventID: "slow", MessageID: "slow", RouteID: "rc", Platform: model.Mattermost, Kind: model.Message, Attachments: file})
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-a.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("upload not started")
	}
	for _, id := range []string{"file2", "file3", "file4", "text"} {
		e := model.Event{EventID: id, MessageID: id, RouteID: "rc", Platform: model.Mattermost, Kind: model.Message}
		if id != "text" {
			e.Attachments = file
		}
		g.Accept(ctx, e)
	}
	deadline := time.After(5 * time.Second)
	for {
		status, _ := s.EventStatus(ctx, "text")
		if status == "completed" {
			break
		}
		select {
		case <-deadline:
			t.Fatal("attachment waiters starved text delivery")
		case <-time.After(10 * time.Millisecond):
		}
	}
	for _, id := range []string{"file2", "file3", "file4"} {
		status, _ := s.EventStatus(ctx, id)
		if status == "completed" {
			t.Fatal("attachment deliveries exceeded shared budget")
		}
	}
	close(a.release)
}

func TestIncompleteFileSnapshotIsRetriedBeforeReceipt(t *testing.T) {
	g, s, _, rc := rcGateway(t)
	ctx := context.Background()
	fileCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/users/human":
			json.NewEncoder(w).Encode(mattermost.User{ID: "human", Username: "alice"})
		case "/api/v4/posts/m/files/info":
			fileCalls++
			if fileCalls == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			json.NewEncoder(w).Encode([]mattermost.FileInfo{{ID: "f", Name: "reply.png", MimeType: "image/png"}})
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := mattermost.New(srv.Client(), srv.URL, "test", []config.Route{{ID: "rc", Type: "rocketchat", MMChannelID: "channel", RCRoomID: "room"}}, nil, nil)
	post := mattermost.Post{ID: "m", UserID: "human", ChannelID: "channel", Message: "edited offline", CreateAt: 100, UpdateAt: 200, EditAt: 200, FileIDs: []string{"f"}}
	if _, err := a.EventFromPost(ctx, post, model.Edit, "bot"); err == nil {
		t.Fatal("incomplete file snapshot was accepted")
	}
	e, err := a.EventFromPost(ctx, post, model.Edit, "bot")
	if err != nil || len(e.Attachments) != 1 {
		t.Fatalf("same-version retry lost attachment: %v", err)
	}
	if added, err := g.Accept(ctx, e); err != nil || !added {
		t.Fatal("complete snapshot not accepted", err)
	}
	j, err := s.FetchDueJob(ctx)
	if err != nil || j == nil {
		t.Fatal("missing creation job", err)
	}
	stored, err := s.GetEvent(ctx, j.EventID)
	if err != nil || stored.Kind != model.Message || len(stored.Attachments) != 1 {
		t.Fatal("retry did not create complete original", err)
	}
	g.deliver(ctx, *j)
	if sends, edits, _, _ := rc.counts(); sends != 1 || edits != 0 {
		t.Fatalf("sends=%d edits=%d", sends, edits)
	}
	if added, err := g.Accept(ctx, e); err != nil || added {
		t.Fatal("replay duplicated delivery", err)
	}
}

func TestReactionToVisibleCopyWaitsForLinkCommit(t *testing.T) {
	for _, source := range []model.Platform{model.Mattermost, model.RocketChat} {
		t.Run(string(source), func(t *testing.T) {
			g, s, mm, rc := rcGateway(t)
			ctx := context.Background()
			origin := model.Mattermost
			target := rc
			if source == model.Mattermost {
				origin = model.RocketChat
				target = mm
			}
			g.Accept(ctx, model.Event{EventID: "create", MessageID: "original", RouteID: "rc", Platform: origin, Kind: model.Message})
			creation, err := s.FetchDueJob(ctx)
			if err != nil || creation == nil {
				t.Fatal("missing creation", err)
			}
			e := model.Event{EventID: "reaction", MessageID: "copy", RouteID: "rc", Platform: source, Kind: model.Reactions, DependencyEventID: "create", ReactionSnapshot: map[string][]string{"👍": {"human"}}, Snapshot: &model.SourceSnapshot{VersionMS: 200, Stream: "reactions", SuppressContent: true, IncludeReactions: true}}
			g.Accept(ctx, e)
			job, err := s.FetchDueJob(ctx)
			if err != nil || job == nil {
				t.Fatal("missing reaction", err)
			}
			g.deliver(ctx, *job)
			if status, _ := s.EventStatus(ctx, job.EventID); status == "completed" {
				t.Fatal("reaction completed before message link")
			}
			link := model.PeerLink{RouteID: "rc", PeerPlatform: model.RocketChat, MMPostID: "original", MMRootID: "original", PeerMessageID: "copy", PeerRootID: "copy", Origin: origin}
			if source == model.Mattermost {
				link.MMPostID = "copy"
				link.MMRootID = "copy"
				link.PeerMessageID = "original"
				link.PeerRootID = "original"
			}
			if err := s.AddPeerLink(ctx, link); err != nil {
				t.Fatal(err)
			}
			if err := s.CompleteJob(ctx, creation.ID, creation.EventID); err != nil {
				t.Fatal(err)
			}
			g.deliver(ctx, *job)
			// The reaction travels back to the original platform.
			if source == model.Mattermost {
				target = rc
			} else {
				target = mm
			}
			if _, _, count, _ := target.counts(); count != 1 {
				t.Fatalf("reaction count=%d", count)
			}
			if status, _ := s.EventStatus(ctx, job.EventID); status != "completed" {
				t.Fatal("reaction did not resume")
			}
		})
	}
}

func TestNewMappingDoesNotImportOldHistory(t *testing.T) {
	g, s, _, _ := rcGateway(t)
	route := g.routes["rc"]
	route.StartAtMS = 1000
	g.routes["rc"] = route
	ctx := context.Background()
	e := model.Event{EventID: "old-source", MessageID: "old-source", RouteID: "rc", Platform: model.Mattermost, Kind: model.Message, CreatedAtMS: 900, Text: "old", Snapshot: &model.SourceSnapshot{VersionMS: 2000}}
	if _, err := g.Accept(ctx, e); err != nil {
		t.Fatal(err)
	}
	if job, err := s.FetchDueJob(ctx); err != nil || job != nil {
		t.Fatal("old history sent to new audience", err)
	}
	e.EventID = "new-source"
	e.MessageID = "new-source"
	e.CreatedAtMS = 1100
	if _, err := g.Accept(ctx, e); err != nil {
		t.Fatal(err)
	}
	if job, err := s.FetchDueJob(ctx); err != nil || job == nil {
		t.Fatal("new message not delivered", err)
	}
}
