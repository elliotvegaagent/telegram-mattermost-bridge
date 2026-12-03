package storage

import (
	"context"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/model"
)

func (s *Store) HasEvent(ctx context.Context, id string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM inbox_events WHERE event_id=?)", id).Scan(&exists)
	return exists, err
}
func (s *Store) IsBridgeCopy(ctx context.Context, route string, p model.Platform, id string) (bool, error) {
	field := "peer_message_id"
	if p == model.Mattermost {
		field = "mm_post_id"
	}
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM peer_links WHERE route_id=? AND `+field+`=? AND origin!=?)`, route, id, p).Scan(&exists)
	return exists, err
}

// Used once to adopt reactions created before explicit echo tracking existed.
func (s *Store) MirroredPeerReactions(ctx context.Context, route, id string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT r.emoji FROM reaction_state r JOIN peer_links l ON l.route_id=r.route_id AND l.mm_post_id=r.source_message_id WHERE r.source='mattermost' AND l.route_id=? AND l.peer_message_id=?`, route, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var emoji string
		if err = rows.Scan(&emoji); err != nil {
			return nil, err
		}
		result = append(result, emoji)
	}
	return result, rows.Err()
}

func (s *Store) EventStatus(ctx context.Context, id string) (string, error) {
	var status string
	err := s.db.QueryRowContext(ctx, "SELECT status FROM inbox_events WHERE event_id=?", id).Scan(&status)
	return status, err
}

// Reactions on multiple chunks of the same delivered post form one aggregate.
func (s *Store) LinkedReactions(ctx context.Context, p model.Platform, route, id string) ([]string, error) {
	source, target := "peer_message_id", "mm_post_id"
	if p == model.Mattermost {
		source, target = "mm_post_id", "peer_message_id"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.emoji,MAX(r.created_at_ms) FROM reaction_state r
 JOIN peer_links l ON l.route_id=r.route_id AND l.`+source+`=r.source_message_id
 WHERE r.source=? AND r.route_id=? AND l.`+target+` IN
 (SELECT `+target+` FROM peer_links WHERE route_id=? AND `+source+`=?)
 GROUP BY r.emoji ORDER BY MAX(r.created_at_ms),r.emoji`, p, route, route, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var emoji string
		var timestamp int64
		if err = rows.Scan(&emoji, &timestamp); err != nil {
			return nil, err
		}
		result = append(result, emoji)
	}
	return result, rows.Err()
}
func (s *Store) CancelEvent(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE outbox_jobs SET state='dead',last_error='smoke_cancelled' WHERE event_id=? AND state!='completed'", id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE inbox_events SET status='cancelled',payload_json=NULL WHERE event_id=? AND status!='completed'", id); err != nil {
		return err
	}
	return tx.Commit()
}

// ImportLegacyLinks is repeatable, including links recovered by older tools.
// Old message IDs and anchors stay intact; the legacy table remains readable.
func (s *Store) ImportLegacyLinks(ctx context.Context, r config.Route) error {
	if r.Peer() != model.Telegram {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO peer_links
 (route_id,peer_platform,peer_room,mm_post_id,peer_message_id,mm_root_id,peer_root_id,origin,part_index)
 SELECT ?, 'telegram', ?, l.mm_post_id,l.tg_message_id,l.mm_root_id,l.tg_anchor_message_id,
 CASE WHEN EXISTS(SELECT 1 FROM inbox_events i WHERE i.source='telegram' AND i.source_message_id=l.tg_message_id) THEN 'telegram' ELSE 'mattermost' END,l.part_index
 FROM message_links l WHERE l.tg_chat_id=?`, r.ID, r.PeerRoom(), r.TGChatID)
	return err
}
func (s *Store) AddPeerLink(ctx context.Context, l model.PeerLink) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO peer_links(route_id,peer_platform,peer_room,mm_post_id,peer_message_id,mm_root_id,peer_root_id,origin,part_index) VALUES(?,?,?,?,?,?,?,?,?)`, l.RouteID, l.PeerPlatform, l.PeerRoom, l.MMPostID, l.PeerMessageID, l.MMRootID, l.PeerRootID, l.Origin, l.PartIndex)
	return err
}
func (s *Store) PeerLinks(ctx context.Context, route string, p model.Platform, id string, root bool) ([]model.PeerLink, error) {
	field := "peer_message_id"
	if p == model.Mattermost {
		field = "mm_post_id"
	}
	if root {
		if p == model.Mattermost {
			field = "mm_root_id"
		} else {
			field = "peer_root_id"
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT route_id,peer_platform,peer_room,mm_post_id,peer_message_id,mm_root_id,peer_root_id,origin,part_index FROM peer_links WHERE route_id=? AND `+field+`=? ORDER BY part_index,rowid`, route, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []model.PeerLink
	for rows.Next() {
		var l model.PeerLink
		if err := rows.Scan(&l.RouteID, &l.PeerPlatform, &l.PeerRoom, &l.MMPostID, &l.PeerMessageID, &l.MMRootID, &l.PeerRootID, &l.Origin, &l.PartIndex); err != nil {
			return nil, err
		}
		result = append(result, l)
	}
	return result, rows.Err()
}
