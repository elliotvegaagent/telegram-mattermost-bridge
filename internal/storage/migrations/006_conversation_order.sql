ALTER TABLE inbox_events ADD COLUMN source_root_id TEXT NOT NULL DEFAULT '';
ALTER TABLE inbox_events ADD COLUMN ordering_key TEXT NOT NULL DEFAULT '';
UPDATE inbox_events SET source_root_id=COALESCE(NULLIF(json_extract(payload_json,'$.root_id'),''),NULLIF(json_extract(payload_json,'$.reply_to_id'),''),source_message_id);
UPDATE inbox_events SET source_root_id=(SELECT original.source_root_id FROM inbox_events original WHERE original.route_id=inbox_events.route_id AND original.source=inbox_events.source AND original.source_message_id=inbox_events.source_message_id AND original.kind='message' ORDER BY original.received_at_ms LIMIT 1)
WHERE kind IN ('edit','delete','reactions','reaction_added','reaction_removed') AND source_root_id=source_message_id AND EXISTS(SELECT 1 FROM inbox_events original WHERE original.route_id=inbox_events.route_id AND original.source=inbox_events.source AND original.source_message_id=inbox_events.source_message_id AND original.kind='message');
UPDATE inbox_events SET ordering_key=source||':'||source_root_id;
UPDATE inbox_events SET ordering_key='mattermost:'||(SELECT l.mm_root_id FROM peer_links l WHERE l.route_id=inbox_events.route_id AND ((inbox_events.source='mattermost' AND l.mm_post_id=inbox_events.source_message_id) OR (inbox_events.source=l.peer_platform AND l.peer_message_id=inbox_events.source_message_id)) ORDER BY l.part_index LIMIT 1)
WHERE EXISTS(SELECT 1 FROM peer_links l WHERE l.route_id=inbox_events.route_id AND ((inbox_events.source='mattermost' AND l.mm_post_id=inbox_events.source_message_id) OR (inbox_events.source=l.peer_platform AND l.peer_message_id=inbox_events.source_message_id)));
CREATE INDEX inbox_ordering ON inbox_events(route_id,ordering_key);
CREATE INDEX inbox_roots ON inbox_events(route_id,source,source_root_id);
CREATE INDEX inbox_source_message ON inbox_events(route_id,source,source_message_id,kind);
