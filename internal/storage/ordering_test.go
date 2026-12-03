package storage

import (
	"context"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"testing"
	"time"
)

func TestRetryInOneDialogDoesNotBlockAnother(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for _, id := range []string{"a", "b"} {
		if _, err := s.Enqueue(ctx, model.Event{EventID: id, Platform: model.RocketChat, Target: model.Mattermost, RouteID: "route", MessageID: id, Kind: model.Message}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.FetchDueJob(ctx)
	if err != nil || first == nil {
		t.Fatal(err)
	}
	s.RetryJob(ctx, *first, "temporary", time.Hour)
	other, err := s.FetchDueJob(ctx)
	if err != nil || other == nil || other.EventID != "b" {
		t.Fatal("unrelated conversation blocked", other, err)
	}
}
func TestOppositeDirectionReplyWaitsForSameDialog(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	s.Enqueue(ctx, model.Event{EventID: "a", Platform: model.RocketChat, Target: model.Mattermost, RouteID: "route", MessageID: "rc-root", Kind: model.Message})
	first, _ := s.FetchDueJob(ctx)
	s.AddPeerLink(ctx, model.PeerLink{RouteID: "route", PeerPlatform: model.RocketChat, PeerRoom: "room", MMPostID: "mm-root", PeerMessageID: "rc-root", MMRootID: "mm-root", PeerRootID: "rc-root", Origin: model.RocketChat})
	s.Enqueue(ctx, model.Event{EventID: "reply", Platform: model.Mattermost, Target: model.RocketChat, RouteID: "route", MessageID: "mm-reply", RootID: "mm-root", Kind: model.Message})
	if j, err := s.FetchDueJob(ctx); err != nil || j != nil {
		t.Fatal("same dialog ran concurrently", j, err)
	}
	s.CompleteJob(ctx, first.ID, first.EventID)
	if j, err := s.FetchDueJob(ctx); err != nil || j == nil || j.EventID != "reply" {
		t.Fatal("reply stuck after parent completion", j, err)
	}
}

func TestDeleteReplyWaitsForUndeliveredCreation(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	s.Enqueue(ctx, model.Event{EventID: "reply", Platform: model.RocketChat, Target: model.Mattermost, RouteID: "route", MessageID: "reply", RootID: "root", Kind: model.Message})
	first, _ := s.FetchDueJob(ctx)
	s.Enqueue(ctx, model.Event{EventID: "delete", Platform: model.RocketChat, Target: model.Mattermost, RouteID: "route", MessageID: "reply", Kind: model.Delete})
	if j, err := s.FetchDueJob(ctx); err != nil || j != nil {
		t.Fatal("delete overtook pending reply", j, err)
	}
	s.CompleteJob(ctx, first.ID, first.EventID)
	if j, err := s.FetchDueJob(ctx); err != nil || j == nil || j.EventID != "delete" {
		t.Fatal("delete did not resume", j, err)
	}
}
