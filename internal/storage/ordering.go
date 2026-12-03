package storage

import (
	"context"
	"database/sql"
	"errors"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

func (s *Store) setOrdering(ctx context.Context, tx *sql.Tx, e model.Event) error {
	root := e.RootID
	if root == "" {
		root = e.ReplyToID
	}
	if root == "" {
		// Deltas can omit their root. Recover the lane from the durable creation.
		var known string
		err := tx.QueryRowContext(ctx, "SELECT source_root_id FROM inbox_events WHERE route_id=? AND source=? AND source_message_id=? AND kind='message' AND source_root_id!='' ORDER BY received_at_ms LIMIT 1", e.RouteID, e.Platform, e.MessageID).Scan(&known)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		root = known
		if root == "" {
			root = e.MessageID
		}
	}
	key := string(e.Platform) + ":" + root
	field := "peer_message_id"
	if e.Platform == model.Mattermost {
		field = "mm_post_id"
	}
	var mmRoot string
	err := tx.QueryRowContext(ctx, "SELECT mm_root_id FROM peer_links WHERE route_id=? AND "+field+" IN (?,?) ORDER BY part_index LIMIT 1", e.RouteID, e.MessageID, root).Scan(&mmRoot)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if mmRoot != "" {
		key = "mattermost:" + mmRoot
	}
	_, err = tx.ExecContext(ctx, "UPDATE inbox_events SET source_root_id=?,ordering_key=? WHERE event_id=?", root, key, e.EventID)
	return err
}
