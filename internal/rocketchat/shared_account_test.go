package rocketchat

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

func TestPreviouslyDroppedManualMessageIsRecoveredOnce(t *testing.T) {
	a, s := testAdapter(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", 404) })
	ctx := context.Background()
	m := Message{ID: "old-manual", Room: "room", Text: "test", User: User{ID: "bot", Username: "bridge"}, TS: Date{time.UnixMilli(2000)}, Updated: Date{time.UnixMilli(2001)}}
	old, _ := json.Marshal(map[string]any{"Version": 2001, "Content": hash([]any{m.Text, []model.Attachment(nil)}), "Reactions": hash(map[string][]string{})})
	if err := s.SetState(ctx, "rc_seen:rc:"+m.ID, string(old)); err != nil {
		t.Fatal(err)
	}
	var events []model.Event
	accept := func(_ context.Context, e model.Event) (bool, error) { events = append(events, e); return true, nil }
	for i := 0; i < 2; i++ {
		if err := a.acceptMessage(ctx, m, accept); err != nil {
			t.Fatal(err)
		}
	}
	if len(events) != 1 || events[0].Kind != model.Message {
		t.Fatalf("recovery should enqueue one creation, got %+v", events)
	}
}

func TestBridgeOwnedMessageAndReactionDoNotEcho(t *testing.T) {
	a, s := testAdapter(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", 404) })
	ctx := context.Background()
	m := Message{ID: "outbound", Room: "room", Text: "forwarded", User: User{ID: "bot", Username: "bridge"}, TS: Date{time.UnixMilli(2000)}, Updated: Date{time.UnixMilli(2001)}}
	s.SetState(ctx, "rc_owned:room:outbound", "true")
	s.SetState(ctx, "rc_managed_reactions:room:outbound", `{"Names":{"👍":true},"BeforeVersion":2000}`)
	m.Reactions = map[string]struct {
		Usernames []string `json:"usernames"`
	}{":+1:": {Usernames: []string{"bridge"}}}
	count := 0
	if err := a.acceptMessage(ctx, m, func(_ context.Context, e model.Event) (bool, error) { count++; return true, nil }); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("bridge actions echoed")
	}
	// A manually added second emoji is still a native input.
	m.Updated.Time = time.UnixMilli(2002)
	m.Reactions[":ok:"] = struct {
		Usernames []string `json:"usernames"`
	}{[]string{"bridge"}}
	if err := a.acceptMessage(ctx, m, func(_ context.Context, e model.Event) (bool, error) {
		if len(e.ReactionSnapshot["🆗"]) != 1 || len(e.ReactionSnapshot["👍"]) != 0 {
			t.Fatal("wrong reaction ownership")
		}
		count++
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("manual reaction not relayed")
	}
}

// Minimized from the live channel: a human uses the same account whose API
// credentials the bridge has. A different, client-generated ID is not an echo.
func TestManualMessageFromCredentialAccountIsDelivered(t *testing.T) {
	a, _ := testAdapter(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", 404) })
	m := Message{ID: "client-generated-id", Room: "room", Text: "test", User: User{ID: "bot", Username: "bridge"}, TS: Date{time.UnixMilli(2000)}, Updated: Date{time.UnixMilli(2001)}}
	var events []model.Event
	if err := a.acceptMessage(context.Background(), m, func(_ context.Context, e model.Event) (bool, error) { events = append(events, e); return true, nil }); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != model.Message {
		t.Fatalf("manual message was dropped: got %d events", len(events))
	}
}

func TestManualReactionFromCredentialAccountIsDelivered(t *testing.T) {
	for _, item := range []struct{ name, emoji string }{{"+1", "👍"}, {"ok", "🆗"}} {
		t.Run(item.name, func(t *testing.T) {
			a, s := testAdapter(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "missing", 404) })
			ctx := context.Background()
			if err := s.AddPeerLink(ctx, model.PeerLink{RouteID: "rc", PeerPlatform: model.RocketChat, PeerRoom: "room", PeerMessageID: "copy", MMPostID: "original", Origin: model.Mattermost}); err != nil {
				t.Fatal(err)
			}
			m := Message{ID: "copy", Room: "room", Text: "forwarded", User: User{ID: "bot", Username: "bridge"}, TS: Date{time.UnixMilli(2000)}, Updated: Date{time.UnixMilli(2001)}}
			m.Reactions = map[string]struct {
				Usernames []string `json:"usernames"`
			}{":" + item.name + ":": {Usernames: []string{"bridge"}}}
			var events []model.Event
			if err := a.acceptMessage(ctx, m, func(_ context.Context, e model.Event) (bool, error) { events = append(events, e); return true, nil }); err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 || events[0].Kind != model.Reactions || len(events[0].ReactionSnapshot[item.emoji]) != 1 {
				t.Fatalf("manual reaction was dropped: got %+v", events)
			}
		})
	}
}
