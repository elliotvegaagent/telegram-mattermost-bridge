package platform

import (
	"strings"
	"testing"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

func TestReactionCodeRoundTrip(t *testing.T) {
	for _, code := range []string{"handshake", "ping_pong", "table_tennis", "heavy_check_mark", "hearts", "clap", "heart_eyes", "panda_face", "custom_team_emoji", "flag-cy", "thumbsup_tone2", strings.Repeat("a", 64)} {
		key, ok := ReactionEmoji(model.RocketChat, code)
		if !ok {
			t.Fatalf("rejected %q", code)
		}
		name, ok := ReactionName(model.RocketChat, key)
		if !ok || name != code {
			t.Fatalf("%q became %q", code, name)
		}
		if _, ok := ReactionEmoji(model.Telegram, code); ok {
			t.Fatalf("Telegram set expanded with %q", code)
		}
	}
	for _, code := range []string{"", "../secret", "a/b", "a:b", ":handshake:", "has space", "<secret>", "x\n", strings.Repeat("a", 65)} {
		if _, ok := ReactionEmoji(model.RocketChat, code); ok {
			t.Fatalf("unsafe code accepted %q", code)
		}
	}
}

func TestExistingReactionKeysRemainStable(t *testing.T) {
	for code, key := range map[string]string{"thumbsup": "👍", "+1": "👍", "thumbsdown": "👎", "heart": "❤️", "ok": "🆗", "ok_hand": "👌"} {
		got, ok := ReactionEmoji(model.RocketChat, code)
		if !ok || got != key {
			t.Fatalf("%q: %q", code, got)
		}
		if _, ok := ReactionName(model.RocketChat, key); !ok {
			t.Fatalf("cannot send persisted key %q", key)
		}
	}
	for key, code := range MattermostByEmoji {
		got, ok := ReactionName(model.Telegram, key)
		if !ok || got != code {
			t.Fatal("Telegram behavior changed")
		}
	}
}
