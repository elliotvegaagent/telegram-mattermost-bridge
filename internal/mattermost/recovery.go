package mattermost

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/platform"
)

// RC routes reconcile authoritative snapshots on socket notifications and on a
// periodic scan. A lost delta or a stale buffered delta cannot leave reactions
// permanently out of sync. The scan is independent of the WebSocket lifecycle.
func (a *Adapter) ReconcileReactions(ctx context.Context, self string, accept AcceptFunc) error {
	if a.recoveryStore == nil {
		return nil
	}
	for route, isRC := range a.rocketRoutes {
		if !isRC {
			continue
		}
		after, err := a.recoveryStore.GetState(ctx, "mattermost_reaction_cursor:"+route, "")
		if err != nil {
			return err
		}
		ids, err := a.recoveryStore.LinkedMattermostPosts(ctx, route, after, 50)
		if err != nil {
			return err
		}
		if len(ids) == 0 && after != "" {
			ids, err = a.recoveryStore.LinkedMattermostPosts(ctx, route, "", 50)
			if err != nil {
				return err
			}
		}
		for _, id := range ids {
			if err = a.reconcilePostReactions(ctx, route, id, self, accept); err != nil {
				return err
			}
			if err = a.recoveryStore.SetState(ctx, "mattermost_reaction_cursor:"+route, id); err != nil {
				return err
			}
		}
		if len(ids) < 50 {
			if err = a.recoveryStore.SetState(ctx, "mattermost_reaction_cursor:"+route, ""); err != nil {
				return err
			}
		}

	}
	return nil
}

// Periodic post reconciliation closes the REST-to-WebSocket handoff window.
// Only RC routes use snapshot recovery; the existing Telegram policy is retained.
func (a *Adapter) ReconcilePosts(ctx context.Context, self string, accept AcceptFunc) error {
	if a.recoveryStore == nil {
		return nil
	}
	checkpoints := map[string]int64{}
	now := time.Now().UnixMilli()
	for route, rc := range a.rocketRoutes {
		if rc {
			raw, err := a.recoveryStore.GetState(ctx, "mattermost_rest_checkpoint_ms:"+route, "")
			if err != nil {
				return err
			}
			if raw == "" {
				raw, err = a.recoveryStore.GetState(ctx, "rocketchat_start_ms:"+route, "0")
				if err != nil {
					return err
				}
			}
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return err
			}
			checkpoints[route] = max64(0, value-300000)
		}
	}
	posts, err := a.CatchUp(ctx, checkpoints)
	if err != nil {
		return err
	}
	for _, post := range posts {
		e, err := a.EventFromPost(ctx, post, kindFromPost(post), self)
		if err != nil {
			return err
		}
		if _, err = accept(ctx, e); err != nil {
			return err
		}
	}
	for route := range checkpoints {
		if err = a.recoveryStore.SetState(ctx, "mattermost_rest_checkpoint_ms:"+route, strconv.FormatInt(now, 10)); err != nil {
			return err
		}
	}
	return nil
}

func (a *Adapter) runPostRecovery(ctx context.Context, self string, accept AcceptFunc) {
	if a.recoveryStore == nil {
		return
	}
	for ctx.Err() == nil {
		if err := a.ReconcilePosts(ctx, self, accept); err != nil && ctx.Err() == nil {
			a.log.Warn("mattermost_post_recovery_failed", "error_type", fmt.Sprintf("%T", err))
		}
		if !sleepContext(ctx, 30*time.Second) {
			return
		}
	}
}

func (a *Adapter) runReactionRecovery(ctx context.Context, self string, accept AcceptFunc) {
	if a.recoveryStore == nil {
		return
	}
	for ctx.Err() == nil {
		if err := a.ReconcileReactions(ctx, self, accept); err != nil && ctx.Err() == nil {
			a.log.Warn("mattermost_reaction_recovery_failed", "error_type", fmt.Sprintf("%T", err))
		}
		if !sleepContext(ctx, 30*time.Second) {
			return
		}
	}
}
func (a *Adapter) reconcilePostReactions(ctx context.Context, route, id, self string, accept AcceptFunc) error {
	a.reactionIngestMu.Lock()
	defer a.reactionIngestMu.Unlock()
	var post Post
	if err := a.jsonRequest(ctx, http.MethodGet, "/posts/"+url.PathEscape(id), nil, nil, &post, 30*time.Second); err != nil {
		if err.Error() == "Mattermost HTTP 404" {
			return nil
		}
		return err
	}
	if post.ChannelID != a.channelIDs[route] || post.DeleteAt != 0 {
		return nil
	}
	var reactions []Reaction
	if err := a.jsonRequest(ctx, http.MethodGet, "/posts/"+url.PathEscape(id)+"/reactions", nil, nil, &reactions, 30*time.Second); err != nil {
		return err
	}
	snapshot := map[string][]string{}
	for _, r := range reactions {
		if r.UserID == self {
			continue
		}
		if emoji, ok := platform.ReactionEmoji(model.RocketChat, r.EmojiName); ok {
			snapshot[emoji] = append(snapshot[emoji], r.UserID)
		}
	}
	dependency := ""
	if post.UserID == self && post.Props["bridge_route_id"] == route {
		dependency, _ = post.Props["bridge_event_id"].(string)
	}
	_, err := accept(ctx, model.Event{DependencyEventID: dependency, EventID: "mm:" + id + ":reaction-snapshot", Platform: model.Mattermost, RouteID: route, Kind: model.Reactions, MessageID: id, RootID: post.RootID, ReactionSnapshot: snapshot, Snapshot: &model.SourceSnapshot{VersionMS: time.Now().UnixMilli(), Stream: "reactions", SuppressContent: true, IncludeReactions: true}})
	return err
}
