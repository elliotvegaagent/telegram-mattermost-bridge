package platform

import (
	"context"
	"errors"
	"strings"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

type SentCallback func(model.SentMessage) error

// LinkedEditor edits all text parts, preserving attachments and thread roots.
type LinkedEditor interface {
	EditLinked(context.Context, model.Event, []string, SentCallback) error
}

type Adapter interface {
	Platform() model.Platform
	FetchAttachment(context.Context, model.Attachment, int64) (model.MaterializedAttachment, error)
	FetchAuthorAvatar(context.Context, model.Event, int64) (*model.MaterializedAttachment, error)
	Send(context.Context, model.Event, model.DeliveryContext, []model.MaterializedAttachment, []string, int, SentCallback, *model.MaterializedAttachment) error
	SendFailureNotice(context.Context, model.Event, string) error
	Edit(context.Context, model.Event, string) error
	Delete(context.Context, model.Event, []string) error
	AcknowledgeDelivery(context.Context, model.Event) error
	SyncReactions(context.Context, model.Event, string, []string) error
}

var MattermostByEmoji = map[string]string{
	"👍": "+1", "👎": "-1", "❤️": "heart", "🔥": "fire",
	"🎉": "tada", "✅": "white_check_mark", "👀": "eyes", "😂": "joy",
}

var EmojiByMattermost = func() map[string]string {
	result := map[string]string{}
	for emoji, name := range MattermostByEmoji {
		result[name] = emoji
	}
	return result
}()

// Preserve existing canonical keys already stored in SQLite. Additional Rocket.Chat
// reactions use their shortcode as the key; Telegram keeps its bounded set.
func ReactionNames(peer model.Platform) map[string]string {
	if peer != model.RocketChat {
		return MattermostByEmoji
	}
	result := map[string]string{}
	for k, v := range MattermostByEmoji {
		result[k] = v
	}
	result["🆗"] = "ok"
	result["👌"] = "ok_hand"
	return result
}
func ReactionEmoji(peer model.Platform, name string) (string, bool) {
	for emoji, n := range ReactionNames(peer) {
		if name == n || name == emoji {
			return emoji, true
		}
	}
	if peer == model.RocketChat {
		switch name {
		case "thumbsup":
			return "👍", true
		case "thumbsdown":
			return "👎", true
		}
	}
	if peer == model.RocketChat && ValidReactionCode(name) {
		return name, true
	}
	return "", false
}

// ErrUnsupportedReaction is returned only for an explicit unknown-emoji response,
// never for authorization, missing messages, rate limits or server errors.
var ErrUnsupportedReaction = errors.New("target does not support reaction code")

// ReactionName resolves persisted canonical keys to the target API shortcode.
func ReactionName(peer model.Platform, key string) (string, bool) {
	if name, ok := ReactionNames(peer)[key]; ok {
		return name, true
	}
	if peer == model.RocketChat && ValidReactionCode(key) {
		return key, true
	}
	return "", false
}

// Mattermost shortcodes are case-insensitive ASCII identifiers, up to 64 bytes.
// Do not accept URLs, whitespace, delimiters or arbitrary source content.
func ValidReactionCode(name string) bool {
	if len(name) == 0 || len(name) > 64 || strings.ToLower(name) != name {
		return false
	}
	for _, c := range name {
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '+') {
			return false
		}
	}
	return true
}

// ReactionTranslator translates a source API shortcode for a configured peer.
type ReactionTranslator func(context.Context, model.Platform, string) (string, error)
