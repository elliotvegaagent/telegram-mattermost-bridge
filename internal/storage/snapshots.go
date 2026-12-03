package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

func digest(v any) string { raw, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func (s *Store) enqueueSnapshot(ctx context.Context, tx *sql.Tx, e model.Event) (bool, error) {
	snapshot := *e.Snapshot
	e.Snapshot = nil
	var deleted bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM source_tombstones WHERE route_id=? AND source=? AND message_id=?)", e.RouteID, e.Platform, e.MessageID).Scan(&deleted); err != nil {
		return false, err
	}
	if deleted {
		return false, nil
	}
	var previous struct {
		Version            int64
		Revision           int64
		Content, Reactions string
		Accepted           bool
	}
	err := tx.QueryRowContext(ctx, "SELECT version_ms,revision,content_hash,reactions_hash,has_message FROM source_snapshots WHERE route_id=? AND source=? AND message_id=? AND stream=?", e.RouteID, e.Platform, e.MessageID, snapshot.Stream).Scan(&previous.Version, &previous.Revision, &previous.Content, &previous.Reactions, &previous.Accepted)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	legacy := errors.Is(err, sql.ErrNoRows)
	if legacy {
		// Adopt only hashes/IDs from old installations. A durable original receipt
		// is authoritative even when the old adapter crashed before writing rc_seen.
		if e.Platform == model.RocketChat && snapshot.Stream == "" {
			var raw string
			er := tx.QueryRowContext(ctx, "SELECT value FROM sync_state WHERE key=?", "rc_seen:"+e.RouteID+":"+e.MessageID).Scan(&raw)
			if er != nil && !errors.Is(er, sql.ErrNoRows) {
				return false, er
			}
			if raw != "" {
				if er = json.Unmarshal([]byte(raw), &previous); er != nil {
					return false, er
				}
			}
		}
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM inbox_events WHERE route_id=? AND source=? AND source_message_id=? AND kind='message') OR EXISTS(SELECT 1 FROM peer_links WHERE route_id=? AND origin=? AND ((?='mattermost' AND mm_post_id=?) OR (?='rocketchat' AND peer_message_id=?)))`, e.RouteID, e.Platform, e.MessageID, e.RouteID, e.Platform, e.Platform, e.MessageID, e.Platform, e.MessageID).Scan(&previous.Accepted)
		if err != nil {
			return false, err
		}
	}
	if snapshot.VersionMS < previous.Version {
		return false, nil
	}
	content := previous.Content
	if !snapshot.SuppressContent {
		content = digest([]any{e.Text, e.Attachments})
	}
	if legacy && e.Platform == model.Mattermost && e.Kind == model.Message && previous.Accepted && previous.Content == "" {
		previous.Content = content
	}
	baseID := e.EventID
	revision := previous.Revision + 1
	changed := false
	if !snapshot.SuppressContent && (!previous.Accepted || content != previous.Content) {
		if e.Kind == model.Message || e.Kind == model.Edit {
			if previous.Accepted {
				e.Kind = model.Edit
				e.EventID = fmt.Sprintf("%s:snapshot-edit:%d:%s:%d", baseID, snapshot.VersionMS, content, revision)
			} else {
				e.Kind = model.Message
				var occupied bool
				if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM inbox_events WHERE event_id=?)", baseID).Scan(&occupied); err != nil {
					return false, err
				}
				if occupied {
					e.EventID = fmt.Sprintf("%s:supported:%d:%s", baseID, snapshot.VersionMS, content)
				}
			}
		}
		added, err := s.enqueueEvent(ctx, tx, e)
		if err != nil {
			return false, err
		}
		changed = changed || added
		previous.Accepted = previous.Accepted || e.Kind == model.Message || e.Kind == model.Edit
	}
	reactions := previous.Reactions
	if snapshot.IncludeReactions {
		if e.ReactionSnapshot == nil {
			e.ReactionSnapshot = map[string][]string{}
		}
		for _, actors := range e.ReactionSnapshot {
			sort.Strings(actors)
		}
		reactions = digest(e.ReactionSnapshot)
		if reactions != previous.Reactions && (len(e.ReactionSnapshot) > 0 || previous.Reactions != "" || snapshot.Stream == "reactions") {
			re := model.Event{DependencyEventID: e.DependencyEventID, EventID: fmt.Sprintf("%s:snapshot-reactions:%d:%s:%d", baseID, snapshot.VersionMS, reactions, revision), RouteID: e.RouteID, Platform: e.Platform, Target: e.Target, Kind: model.Reactions, MessageID: e.MessageID, RootID: e.RootID, ReactionSnapshot: e.ReactionSnapshot, CreatedAtMS: snapshot.VersionMS}
			added, err := s.enqueueEvent(ctx, tx, re)
			if err != nil {
				return false, err
			}
			changed = changed || added
		}
	}
	if !changed {
		revision = previous.Revision
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO source_snapshots(route_id,source,message_id,stream,version_ms,revision,content_hash,reactions_hash,has_message) VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(route_id,source,message_id,stream) DO UPDATE SET version_ms=excluded.version_ms,revision=excluded.revision,content_hash=excluded.content_hash,reactions_hash=excluded.reactions_hash,has_message=excluded.has_message`, e.RouteID, e.Platform, e.MessageID, snapshot.Stream, snapshot.VersionMS, revision, content, reactions, previous.Accepted)
	if err != nil {
		return false, err
	}
	// Even unchanged snapshots advance an ingestion checkpoint, atomically.
	if e.CheckpointKey != "" && e.CheckpointValue != nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO sync_state(key,value,updated_at_ms) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=CASE WHEN CAST(excluded.value AS INTEGER)>CAST(sync_state.value AS INTEGER) THEN excluded.value ELSE sync_state.value END,updated_at_ms=excluded.updated_at_ms`, e.CheckpointKey, *e.CheckpointValue, nowMS())
	}
	return changed, err
}
