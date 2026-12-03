package rocketchat

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
)

func (a *Adapter) isBridgeMessage(ctx context.Context, route string, m Message) (bool, error) {
	if m.User.ID != a.userID {
		return false, nil
	}
	owned, err := a.store.GetState(ctx, "rc_owned:"+m.Room+":"+m.ID, "")
	if err != nil {
		return false, err
	}
	if owned == "true" {
		return true, nil
	}
	linked, err := a.store.IsBridgeCopy(ctx, route, model.RocketChat, m.ID)
	if err != nil || linked {
		return linked, err
	}
	files := append([]File(nil), m.Files...)
	if m.File != nil {
		files = append(files, *m.File)
	}
	for _, f := range files {
		v, err := a.store.GetState(ctx, "rc_owned_file:"+m.Room+":"+f.ID, "")
		if err != nil {
			return false, err
		}
		if v == "true" {
			return true, nil
		}
	}
	return false, nil
}

type reactionClaims struct {
	Names         map[string]bool
	BeforeVersion int64
}

func (a *Adapter) selfReactions(m Message) map[string]bool {
	result := map[string]bool{}
	for name, r := range m.Reactions {
		emoji, ok := platform.ReactionEmoji(model.RocketChat, strings.Trim(name, ":"))
		if !ok {
			continue
		}
		for _, u := range r.Usernames {
			if u == a.username {
				result[emoji] = true
			}
		}
	}
	return result
}
func (a *Adapter) saveClaims(ctx context.Context, m Message, c reactionClaims) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return a.store.SetState(ctx, "rc_managed_reactions:"+m.Room+":"+m.ID, string(raw))
}
func (a *Adapter) loadClaims(ctx context.Context, route string, m Message) (reactionClaims, error) {
	c := reactionClaims{Names: map[string]bool{}}
	raw, err := a.store.GetState(ctx, "rc_managed_reactions:"+m.Room+":"+m.ID, "")
	if err != nil {
		return c, err
	}
	if raw != "" {
		err = json.Unmarshal([]byte(raw), &c)
		return c, err
	}
	// Adopt existing mirrored reactions once, without claiming unrelated manual
	// reactions by the credential account.
	previous, err := a.store.MirroredPeerReactions(ctx, route, m.ID)
	if err != nil {
		return c, err
	}
	current := a.selfReactions(m)
	for _, emoji := range previous {
		if current[emoji] {
			c.Names[emoji] = true
		}
	}
	return c, a.saveClaims(ctx, m, c)
}
