package storage

import (
	"context"
	"database/sql"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"path/filepath"
	"testing"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

func TestPeerMigrationPreservesLegacyAnchorsAndOffset(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	s.SetState(ctx, "telegram_offset", "12345")
	if err := s.Initialize(ctx, 100, 0, []string{"rc"}, false); err != nil {
		t.Fatal(err)
	}
	value, _ := s.GetState(ctx, "telegram_offset", "")
	if value != "12345" {
		t.Fatal("Rocket.Chat initialization reset Telegram")
	}
	s.AddLink(ctx, model.MessageLink{MMPostID: "mm", TGChatID: -100, TGMessageID: "tg", MMRootID: "mmroot", TGAnchorMessageID: "tgroot"})
	route := config.Route{ID: "tg", TGChatID: -100, MMChannelID: "channel"}
	for i := 0; i < 2; i++ {
		if err := s.ImportLegacyLinks(ctx, route); err != nil {
			t.Fatal(err)
		}
	}
	links, err := s.PeerLinks(ctx, "tg", model.Telegram, "tg", false)
	if err != nil || len(links) != 1 || links[0].MMRootID != "mmroot" || links[0].PeerRootID != "tgroot" {
		t.Fatalf("%+v %v", links, err)
	}
	unrelated, _ := s.PeerLinks(ctx, "rc", model.RocketChat, "tg", false)
	if len(unrelated) != 0 {
		t.Fatal("cross-route lookup")
	}
}

func TestReactionSnapshotKeepsOtherActors(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	e := model.Event{EventID: "first", Platform: model.RocketChat, Target: model.Mattermost, Kind: model.Reactions, RouteID: "rc", MessageID: "m", ReactionSnapshot: map[string][]string{"👍": {"a", "b"}}}
	s.Enqueue(ctx, e)
	e.EventID = "second"
	e.ReactionSnapshot = map[string][]string{"👍": {"b"}}
	s.Enqueue(ctx, e)
	active, err := s.ActiveReactions(ctx, model.RocketChat, "rc", "m")
	if err != nil || len(active) != 1 {
		t.Fatal(active, err)
	}
	e.EventID = "third"
	e.ReactionSnapshot = map[string][]string{}
	s.Enqueue(ctx, e)
	active, err = s.ActiveReactions(ctx, model.RocketChat, "rc", "m")
	if err != nil || len(active) != 0 {
		t.Fatal(active, err)
	}
}

func TestUnsupportedEventKeepsOnlyDiagnostics(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	offset := "52"
	e := model.Event{EventID: "tg:51:unsupported", Platform: model.Telegram, Kind: model.Unsupported, MessageID: "15", RouteID: "default", Text: "private text", ContentType: "rich_message", DiagnosticReason: "unsupported_rich_message", CheckpointKey: "telegram_offset", CheckpointValue: &offset}
	for i := 0; i < 2; i++ {
		inserted, err := s.Enqueue(ctx, e)
		if err != nil || inserted != (i == 0) {
			t.Fatalf("enqueue %v %v", inserted, err)
		}
	}
	var status, kind, reason, route string
	var payload sql.NullString
	var completed sql.NullInt64
	if err := s.db.QueryRow("SELECT status,content_type,diagnostic_reason,route_id,payload_json,completed_at_ms FROM inbox_events WHERE event_id=?", e.EventID).Scan(&status, &kind, &reason, &route, &payload, &completed); err != nil {
		t.Fatal(err)
	}
	if status != "unsupported" || kind != "rich_message" || reason != "unsupported_rich_message" || route != "default" || payload.Valid || completed.Valid {
		t.Fatalf("incorrect diagnostics: %s %s %s %s %#v %#v", status, kind, reason, route, payload, completed)
	}
	if job, err := s.FetchDueJob(ctx); err != nil || job != nil {
		t.Fatal("unsupported event queued for delivery")
	}
	if got, err := s.GetState(ctx, "telegram_offset", ""); err != nil || got != "52" {
		t.Fatal("offset was not persisted")
	}
}

func newStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "bridge.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestEnqueueIsDurableAndDeduplicated(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	checkpoint := "42"
	event := model.Event{EventID: "tg:41:message", Platform: model.Telegram, Kind: model.Message, MessageID: "8", MessageIDs: []string{"8"}, AuthorID: "1", AuthorName: "A", RouteID: "default", Text: "secret body", CheckpointKey: "telegram_offset", CheckpointValue: &checkpoint}
	inserted, err := store.Enqueue(ctx, event)
	if err != nil || !inserted {
		t.Fatalf("first enqueue: %v %v", inserted, err)
	}
	inserted, err = store.Enqueue(ctx, event)
	if err != nil || inserted {
		t.Fatalf("duplicate enqueue: %v %v", inserted, err)
	}
	job, err := store.FetchDueJob(ctx)
	if err != nil || job == nil || job.Target != model.Mattermost {
		t.Fatalf("job: %#v %v", job, err)
	}
	stored, err := store.GetEvent(ctx, event.EventID)
	if err != nil || stored.Text != "secret body" {
		t.Fatalf("event: %#v %v", stored, err)
	}
	if err := store.CompleteJob(ctx, job.ID, event.EventID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetEvent(ctx, event.EventID); err == nil {
		t.Fatal("completed event body must be removed")
	}
	offset, err := store.GetState(ctx, "telegram_offset", "")
	if err != nil || offset != "42" {
		t.Fatalf("offset %q %v", offset, err)
	}
}

func TestMessageLinksAndReactionAggregation(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	link := model.MessageLink{MMPostID: "mm1", TGChatID: -100, TGMessageID: "10", MMRootID: "mm1", TGAnchorMessageID: "10"}
	if err := store.AddLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	if got, err := store.FindByTG(ctx, -100, "10"); err != nil || got == nil || got.MMPostID != "mm1" {
		t.Fatalf("link %#v %v", got, err)
	}
	if err := store.AddLink(ctx, model.MessageLink{MMPostID: "mm1", TGChatID: -100, TGMessageID: "11", MMRootID: "mm1", TGAnchorMessageID: "10", PartIndex: 1}); err != nil {
		t.Fatal(err)
	}
	for i, emoji := range []string{"👍", "🔥"} {
		event := model.Event{EventID: "r" + string(rune('0'+i)), Platform: model.Telegram, Kind: model.ReactionAdded, MessageID: "10", MessageIDs: []string{"10"}, AuthorID: "u" + string(rune('0'+i)), AuthorName: "A", RouteID: "default", Reaction: emoji, CreatedAtMS: int64(i + 1)}
		if _, err := store.Enqueue(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	links, err := store.FindTelegramDeleteTargetsByMM(ctx, "mm1")
	if err != nil || len(links) != 1 || links[0].TGMessageID != "11" {
		t.Fatalf("bridge-owned links %#v %v", links, err)
	}
	got, err := store.ActiveReactions(ctx, model.Telegram, "default", "10")
	if err != nil || len(got) != 2 || got[1] != "🔥" {
		t.Fatalf("reactions %#v %v", got, err)
	}
}

func TestFindByTGPrefersNewestLinkWhenMessageIDWasReused(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	oldLink := model.MessageLink{MMPostID: "deleted-root", TGChatID: -100, TGMessageID: "6", MMRootID: "deleted-root", TGAnchorMessageID: "6"}
	newLink := model.MessageLink{MMPostID: "current-root", TGChatID: -100, TGMessageID: "6", MMRootID: "current-root", TGAnchorMessageID: "6"}
	if err := store.AddLink(ctx, oldLink); err != nil {
		t.Fatal(err)
	}
	if err := store.AddLink(ctx, newLink); err != nil {
		t.Fatal(err)
	}

	got, err := store.FindByTG(ctx, -100, "6")
	if err != nil || got == nil || got.MMRootID != "current-root" {
		t.Fatalf("expected newest link, got %#v, err %v", got, err)
	}
}

func TestMigrationsAreIdempotent(t *testing.T) {
	store := newStore(t)
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}
