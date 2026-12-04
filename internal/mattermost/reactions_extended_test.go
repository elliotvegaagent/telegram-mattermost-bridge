package mattermost

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

func TestExtendedReactionsSyncAndRemoval(t *testing.T) {
	ctx := context.Background()
	current := []Reaction{{UserID: "person", PostID: "post", EmojiName: "clap"}}
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET":
			json.NewEncoder(w).Encode(current)
		case r.Method == "POST":
			var rx Reaction
			json.NewDecoder(r.Body).Decode(&rx)
			calls++
			if rx.EmojiName == "absent_custom" {
				w.WriteHeader(404)
				fmt.Fprint(w, `{"id":"app.emoji.get_by_name.no_result","message":"SECRET"}`)
				return
			}
			current = append(current, rx)
			fmt.Fprint(w, `{}`)
		case r.Method == "DELETE":
			code := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			for i, rx := range current {
				if rx.UserID == "bot" && rx.EmojiName == code {
					current = append(current[:i], current[i+1:]...)
					break
				}
			}
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()
	a := New(srv.Client(), srv.URL, "SECRET", []config.Route{{ID: "rc", Type: "rocketchat", MMChannelID: "channel", RCRoomID: "room"}}, nil, nil)
	a.selfUserID = "bot"
	a.SetReactionTranslator(func(_ context.Context, _ model.Platform, code string) (string, error) {
		if code == "custom_team" {
			return "rc_custom_team", nil
		}
		return code, nil
	})
	e := model.Event{Platform: model.RocketChat, RouteID: "rc"}
	desired := []string{"absent_custom", "handshake", "ping_pong", "custom_team", "👍"}
	if err := a.SyncReactions(ctx, e, "post", desired); err != nil {
		t.Fatal(err)
	}
	mapped := false
	for _, rx := range current {
		mapped = mapped || rx.EmojiName == "rc_custom_team"
	}
	if !mapped || len(current) != 5 || calls != 5 {
		t.Fatalf("current=%+v calls=%d", current, calls)
	}
	if err := a.SyncReactions(ctx, e, "post", desired); err != nil {
		t.Fatal(err)
	}
	if len(current) != 5 || calls != 6 {
		t.Fatalf("duplicate reaction: %+v calls=%d", current, calls)
	}
	if err := a.SyncReactions(ctx, e, "post", nil); err != nil {
		t.Fatal(err)
	}
	if len(current) != 1 || current[0].UserID != "person" {
		t.Fatalf("human reaction removed: %+v", current)
	}
	for _, code := range []string{"handshake", "ping_pong", "custom_team"} {
		event := a.EventFromReaction(Reaction{UserID: "person", PostID: "post", EmojiName: code}, model.ReactionAdded, "channel", "bot")
		if event.Reaction != code || event.Kind == model.Ignored {
			t.Fatalf("MM ingress dropped %q", code)
		}
	}
}

func TestUnknownEmojiIsNotGenericHTTPFailure(t *testing.T) {
	for _, status := range []int{400, 403, 404, 429, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					fmt.Fprint(w, `[]`)
					return
				}
				w.WriteHeader(status)
				fmt.Fprint(w, `{"id":"unrelated.error","message":"SECRET"}`)
			}))
			defer srv.Close()
			a := New(srv.Client(), srv.URL, "SECRET", nil, nil, nil)
			a.selfUserID = "bot"
			err := a.SyncReactions(context.Background(), model.Event{Platform: model.RocketChat}, "post", []string{"handshake"})
			if err == nil || strings.Contains(err.Error(), "SECRET") {
				t.Fatalf("error swallowed or leaked: %v", err)
			}
		})
	}
}
