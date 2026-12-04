package rocketchat

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

func TestExtendedReactionClaimsAndRemoval(t *testing.T) {
	ctx := context.Background()
	m := Message{ID: "post", Room: "room", Text: "body", User: User{ID: "person", Username: "person"}, TS: Date{time.UnixMilli(2000)}, Updated: Date{time.UnixMilli(3000)}}
	m.Reactions = map[string]struct {
		Usernames []string `json:"usernames"`
	}{":clap:": {[]string{"bridge", "person"}}}
	calls := 0
	a, s := testAdapter(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			json.NewEncoder(w).Encode(map[string]any{"success": true, "message": m})
			return
		}
		var req struct {
			Emoji       string `json:"emoji"`
			ShouldReact bool   `json:"shouldReact"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		calls++
		if req.Emoji == "absent_custom" {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"errorType":"error-not-allowed","error":"Invalid emoji provided. [error-not-allowed]"}`)
			return
		}
		key := ":" + req.Emoji + ":"
		if req.ShouldReact {
			m.Reactions[key] = struct {
				Usernames []string `json:"usernames"`
			}{[]string{"bridge"}}
		} else {
			delete(m.Reactions, key)
		}
		m.Updated.Time = m.Updated.Time.Add(time.Millisecond)
		fmt.Fprint(w, `{"success":true}`)
	})
	a.SetReactionTranslator(func(_ context.Context, _ model.Platform, code string) (string, error) {
		if code == "custom_team" {
			return "mm_custom_team", nil
		}
		return code, nil
	})
	e := model.Event{Platform: model.Mattermost, RouteID: "rc"}
	desired := []string{"absent_custom", "handshake", "ping_pong", "custom_team", "clap", "👍"}
	if err := a.SyncReactions(ctx, e, "post", desired); err != nil {
		t.Fatal(err)
	}
	if len(m.Reactions) != 5 || calls != 5 {
		t.Fatalf("reactions=%v calls=%d", m.Reactions, calls)
	}
	claims, err := a.loadClaims(ctx, "rc", m)
	if err != nil {
		t.Fatal(err)
	}
	if len(claims.Names) != 4 || claims.Names["clap"] || claims.Names["absent_custom"] || !claims.Names["mm_custom_team"] {
		t.Fatalf("incorrect claims: %+v", claims)
	}
	// Reprocessing must not duplicate reactions or echo bridge-owned additions.
	if err := a.SyncReactions(ctx, e, "post", desired); err != nil {
		t.Fatal(err)
	}
	if len(m.Reactions) != 5 || calls != 6 {
		t.Fatalf("not idempotent: %v calls=%d", m.Reactions, calls)
	}
	var events []model.Event
	if err := a.acceptMessage(ctx, m, captureReceipts(t, s, &events)); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Kind == model.Reactions {
			found = true
			if len(ev.ReactionSnapshot) != 1 || len(ev.ReactionSnapshot["clap"]) != 2 {
				t.Fatalf("echo: %+v", ev)
			}
		}
	}
	if !found {
		t.Fatal("manual reaction missing")
	}
	if err := a.SyncReactions(ctx, e, "post", nil); err != nil {
		t.Fatal(err)
	}
	if len(m.Reactions) != 1 || len(m.Reactions[":clap:"].Usernames) != 2 {
		t.Fatal("manual reaction removed")
	}
}

func TestUnsupportedReactionDoesNotHidePermissionOrNetworkErrors(t *testing.T) {
	for _, status := range []int{400, 403, 404, 429, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			a, _ := testAdapter(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					fmt.Fprint(w, `{"success":true,"message":{"_id":"post","rid":"room"}}`)
					return
				}
				w.WriteHeader(status)
				fmt.Fprint(w, `{"errorType":"error-not-allowed","error":"Not allowed"}`)
			})
			if err := a.SyncReactions(context.Background(), model.Event{RouteID: "rc"}, "post", []string{"handshake"}); err == nil {
				t.Fatal("real error swallowed")
			}
		})
	}
}
