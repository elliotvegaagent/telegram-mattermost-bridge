package gateway

import (
	"context"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
)

func TestRocketChatRouteThreadsOwnershipAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	store, err := storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rc := &fakeAdapter{platform: model.RocketChat}
	mm := &fakeAdapter{platform: model.Mattermost}
	routes := []config.Route{{ID: "rc", Type: "rocketchat", RCRoomID: "room", MMChannelID: "channel"}}
	adapters := map[model.Platform]platform.Adapter{model.RocketChat: rc, model.Mattermost: mm}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	g, err := New(store, adapters, routes, 1024, logger)
	if err != nil {
		t.Fatal(err)
	}
	e := model.Event{EventID: "root", RouteID: "rc", Platform: model.RocketChat, Kind: model.Message, MessageID: "rc-root", Text: "Hi"}
	if _, err = g.Accept(ctx, e); err != nil {
		t.Fatal(err)
	}
	// Crash with durable input but no external delivery.
	store.Close()
	store, err = storage.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	g, err = New(store, adapters, routes, 1024, logger)
	if err != nil {
		t.Fatal(err)
	}
	deliver := func() {
		t.Helper()
		job, err := store.FetchDueJob(ctx)
		if err != nil || job == nil {
			t.Fatal(job, err)
		}
		g.deliver(ctx, *job)
	}
	deliver()
	links, _ := store.PeerLinks(ctx, "rc", model.RocketChat, "rc-root", false)
	if len(links) != 1 || links[0].MMPostID != "mattermost-1" {
		t.Fatal(links)
	}
	if inserted, err := g.Accept(ctx, e); err != nil || inserted {
		t.Fatal("duplicate accepted")
	}
	reply := model.Event{EventID: "reply", RouteID: "rc", Platform: model.Mattermost, Kind: model.Message, MessageID: "mm-reply", RootID: "mattermost-1", Text: "Reply", Attachments: []model.Attachment{{FileID: "mm-file", FileName: "reply.png"}}}
	if _, err = g.Accept(ctx, reply); err != nil {
		t.Fatal(err)
	}
	deliver()
	if rc.contextAt(0).AnchorID != "rc-root" {
		t.Fatal(rc.contextAt(0))
	}
	// A file posted using Reply in RC must use the existing MM root too.
	incomingFile := model.Event{EventID: "file-reply", RouteID: "rc", Platform: model.RocketChat, Kind: model.Message, MessageID: "rc-file", RootID: "rc-root", ReplyToID: "rc-root", Attachments: []model.Attachment{{FileID: "rc-file-url", FileName: "reply.png"}}}
	if _, err = g.Accept(ctx, incomingFile); err != nil {
		t.Fatal(err)
	}
	deliver()
	if mm.contextAt(1).RootID != "mattermost-1" {
		t.Fatal(mm.contextAt(1))
	}
	// Deleting a bridge copy in MM must never delete the user's RC original.
	del := model.Event{EventID: "copy-delete", RouteID: "rc", Platform: model.Mattermost, Kind: model.Delete, MessageID: "mattermost-1"}
	g.Accept(ctx, del)
	deliver()
	if len(rc.deleteTargets()) != 0 {
		t.Fatal("original deleted")
	}
	del.EventID = "original-delete"
	del.Platform = model.RocketChat
	del.MessageID = "rc-root"
	g.Accept(ctx, del)
	deliver()
	if len(mm.deleteTargets()) != 1 || mm.deleteTargets()[0] != "mattermost-1" {
		t.Fatal(mm.deleteTargets())
	}
	// Namespaces include route and platform, even when opaque IDs coincide.
	if _, err = g.Accept(ctx, model.Event{EventID: "bad", RouteID: "rc", Platform: model.Telegram, Kind: model.Message}); err == nil {
		t.Fatal("wrong adapter accepted")
	}
}
