package rocketchat

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/storage"
)

type failedSeenStore struct{ *storage.Store }

func (s failedSeenStore) SetState(ctx context.Context, key, value string) error {
	if len(key) >= 8 && key[:8] == "rc_seen:" {
		return errors.New("simulated crash before seen checkpoint")
	}
	return s.Store.SetState(ctx, key, value)
}
func TestRecoveryKeepsEditAfterInterruptedFirstReceipt(t *testing.T) {
	a, s := testAdapter(t, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	ctx := context.Background()
	a.store = failedSeenStore{s}
	accept := func(ctx context.Context, e model.Event) (bool, error) {
		e.Target = model.Mattermost
		return s.Enqueue(ctx, e)
	}
	m := Message{ID: "message", Room: "room", Text: "before", User: User{ID: "human"}, TS: Date{time.UnixMilli(10)}, Updated: Date{time.UnixMilli(10)}}
	// The old implementation persists the event then fails persisting rc_seen.
	// The new implementation has no second write outside the receipt transaction.
	_ = a.acceptMessage(ctx, m, accept)
	a.store = s
	m.Text = "after"
	m.Updated.Time = time.UnixMilli(20)
	if err := a.acceptMessage(ctx, m, accept); err != nil {
		t.Fatal(err)
	}
	var got []model.Event
	for {
		j, err := s.FetchDueJob(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if j == nil {
			break
		}
		e, err := s.GetEvent(ctx, j.EventID)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, e)
		s.CompleteJob(ctx, j.ID, j.EventID)
	}
	if len(got) != 2 || got[0].Text != "before" || got[1].Kind != model.Edit || got[1].Text != "after" {
		t.Fatalf("lost edit after interrupted receipt: %+v", got)
	}
}
func TestCatchUpAcceptsParentBeforeReplyEvenAcrossPages(t *testing.T) {
	root := Message{ID: "root", Room: "room", Text: "edited root", User: User{ID: "human"}, TS: Date{time.UnixMilli(10)}, Updated: Date{time.UnixMilli(30)}}
	reply := Message{ID: "reply", Room: "room", Thread: "root", Text: "reply", User: User{ID: "human"}, TS: Date{time.UnixMilli(20)}, Updated: Date{time.UnixMilli(20)}}
	a, s := testAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/chat.getMessage":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "message": root})
		case "/api/v1/chat.syncMessages":
			if r.URL.Query().Get("next") == "page2" {
				json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{"updated": []Message{root}}})
			} else {
				json.NewEncoder(w).Encode(map[string]any{"success": true, "result": map[string]any{"updated": []Message{reply}, "cursor": map[string]any{"next": map[string]string{"UPDATED": "page2"}}}})
			}
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	if err := a.CatchUp(ctx, func(ctx context.Context, e model.Event) (bool, error) {
		e.Target = model.Mattermost
		return s.Enqueue(ctx, e)
	}); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for {
		j, err := s.FetchDueJob(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if j == nil {
			break
		}
		e, _ := s.GetEvent(ctx, j.EventID)
		if e.Kind == model.Message {
			ids = append(ids, e.MessageID)
		}
		s.CompleteJob(ctx, j.ID, j.EventID)
	}
	if len(ids) != 2 || ids[0] != "root" || ids[1] != "reply" {
		t.Fatalf("parent delivered after reply: %v", ids)
	}
}

// Observe durable outputs, rather than coupling adapter tests to whether
// create/edit classification happens inside the normalizer or the inbox.
func captureReceipts(t *testing.T, s *storage.Store, events *[]model.Event) AcceptFunc {
	t.Helper()
	return func(ctx context.Context, e model.Event) (bool, error) {
		e.Target = model.Mattermost
		inserted, err := s.Enqueue(ctx, e)
		if err != nil {
			return false, err
		}
		for {
			j, err := s.FetchDueJob(ctx)
			if err != nil {
				return false, err
			}
			if j == nil {
				break
			}
			saved, err := s.GetEvent(ctx, j.EventID)
			if err != nil {
				return false, err
			}
			*events = append(*events, saved)
			if err = s.CompleteJob(ctx, j.ID, j.EventID); err != nil {
				return false, err
			}
		}
		return inserted, nil
	}
}

func TestStaleSnapshotCannotEraseBridgeReactionOwnership(t *testing.T) {
	a, s := testAdapter(t, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	ctx := context.Background()
	s.SetState(ctx, "rc_owned:room:copy", "true")
	s.SetState(ctx, "rc_managed_reactions:room:copy", `{"Names":{"👍":true},"BeforeVersion":20}`)
	m := Message{ID: "copy", Room: "room", Text: "copy", User: User{ID: "bot"}, TS: Date{time.UnixMilli(10)}, Updated: Date{time.UnixMilli(30)}}
	m.Reactions = map[string]struct {
		Usernames []string `json:"usernames"`
	}{":+1:": {Usernames: []string{"bridge"}}}
	var events []model.Event
	accept := captureReceipts(t, s, &events)
	if err := a.acceptMessage(ctx, m, accept); err != nil {
		t.Fatal(err)
	}
	stale := m
	stale.Updated.Time = time.UnixMilli(25)
	stale.Reactions = nil
	if err := a.acceptMessage(ctx, stale, accept); err != nil {
		t.Fatal(err)
	}
	m.Updated.Time = time.UnixMilli(31)
	if err := a.acceptMessage(ctx, m, accept); err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatal("stale snapshot turned bridge reaction into human reaction", events)
	}
}

func TestReactionOnVisibleCopyPreservesCreationDependency(t *testing.T) {
	a, s := testAdapter(t, func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) })
	ctx := context.Background()
	s.SetState(ctx, "rc_owned:room:copy", "true")
	s.SetState(ctx, "rc_owned_event:room:copy", "creation")
	m := Message{ID: "copy", Room: "room", Text: "copy", User: User{ID: "bot"}, TS: Date{time.UnixMilli(10)}, Updated: Date{time.UnixMilli(30)}}
	m.Reactions = map[string]struct {
		Usernames []string `json:"usernames"`
	}{":+1:": {Usernames: []string{"human"}}}
	var events []model.Event
	if err := a.acceptMessage(ctx, m, captureReceipts(t, s, &events)); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != model.Reactions || events[0].DependencyEventID != "creation" {
		t.Fatal("missing creation dependency", events)
	}
}
