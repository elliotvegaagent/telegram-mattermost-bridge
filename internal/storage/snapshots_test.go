package storage

import (
	"context"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"testing"
)

func TestSnapshotRollsBackReceiptAndJobTogether(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	e := model.Event{EventID: "source:message", Platform: model.RocketChat, Target: model.Mattermost, RouteID: "route", MessageID: "m", Kind: model.Message, Text: "before", Snapshot: &model.SourceSnapshot{VersionMS: 1}}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_snapshot BEFORE INSERT ON source_snapshots BEGIN SELECT RAISE(ABORT,'disk fault'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Enqueue(ctx, e); err == nil {
		t.Fatal("fault not exercised")
	}
	if has, err := s.HasEvent(ctx, e.EventID); err != nil || has {
		t.Fatal("partial receipt survived rollback", err)
	}
	if j, err := s.FetchDueJob(ctx); err != nil || j != nil {
		t.Fatal("partial outbox survived rollback", err)
	}
	s.db.Exec("DROP TRIGGER fail_snapshot")
	if _, err := s.Enqueue(ctx, e); err != nil {
		t.Fatal(err)
	}
	e.Text = "after"
	e.Snapshot.VersionMS = 2
	if _, err := s.Enqueue(ctx, e); err != nil {
		t.Fatal(err)
	}
	if changed, err := s.Enqueue(ctx, e); err != nil || changed {
		t.Fatal("replay generated duplicate", err)
	}
	e.Text = "stale"
	e.Snapshot.VersionMS = 1
	if changed, err := s.Enqueue(ctx, e); err != nil || changed {
		t.Fatal("stale snapshot accepted", err)
	}
}

func TestReactionTransitionsWithEqualTimestampAreNotLost(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	e := model.Event{EventID: "m:reactions", Platform: model.RocketChat, Target: model.Mattermost, RouteID: "route", MessageID: "m", Kind: model.Reactions, Snapshot: &model.SourceSnapshot{VersionMS: 1, SuppressContent: true, IncludeReactions: true}}
	for _, snapshot := range []map[string][]string{{"👍": {"a"}}, {}, {"👍": {"a"}}} {
		e.ReactionSnapshot = snapshot
		if changed, err := s.Enqueue(ctx, e); err != nil || !changed {
			t.Fatal("reaction transition deduplicated", err)
		}
		job, err := s.FetchDueJob(ctx)
		if err != nil || job == nil {
			t.Fatal("missing transition", err)
		}
		s.CompleteJob(ctx, job.ID, job.EventID)
	}
	active, _ := s.ActiveReactions(ctx, model.RocketChat, "route", "m")
	if len(active) != 1 {
		t.Fatal("re-added reaction lost")
	}
}

func TestLegacyCommittedReceiptWithoutSeenCreatesEdit(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	e := model.Event{EventID: "rc:room:m:message", Platform: model.RocketChat, Target: model.Mattermost, RouteID: "route", MessageID: "m", Kind: model.Message, Text: "before"}
	s.Enqueue(ctx, e)
	j, _ := s.FetchDueJob(ctx)
	s.CompleteJob(ctx, j.ID, j.EventID)
	e.Text = "after"
	e.Snapshot = &model.SourceSnapshot{VersionMS: 20}
	if _, err := s.Enqueue(ctx, e); err != nil {
		t.Fatal(err)
	}
	j, err := s.FetchDueJob(ctx)
	if err != nil || j == nil {
		t.Fatal("legacy crash gap swallowed edit", err)
	}
	got, _ := s.GetEvent(ctx, j.EventID)
	if got.Kind != model.Edit || got.Text != "after" {
		t.Fatal(got)
	}
}

func TestBufferedSnapshotAfterDeletionCannotResurrectMessage(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	s.Enqueue(ctx, model.Event{EventID: "delete", RouteID: "route", Platform: model.RocketChat, Target: model.Mattermost, MessageID: "m", Kind: model.Delete})
	j, _ := s.FetchDueJob(ctx)
	s.CompleteJob(ctx, j.ID, j.EventID)
	e := model.Event{EventID: "m:message", RouteID: "route", Platform: model.RocketChat, Target: model.Mattermost, MessageID: "m", Kind: model.Message, Text: "stale buffered message", Snapshot: &model.SourceSnapshot{VersionMS: 100}}
	if changed, err := s.Enqueue(ctx, e); err != nil || changed {
		t.Fatal("deleted message resurrected", err)
	}
	if j, err := s.FetchDueJob(ctx); err != nil || j != nil {
		t.Fatal("deleted message queued", err)
	}
}
