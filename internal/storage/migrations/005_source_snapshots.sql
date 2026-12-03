CREATE TABLE source_snapshots (
 route_id TEXT NOT NULL, source TEXT NOT NULL, message_id TEXT NOT NULL, stream TEXT NOT NULL,
 version_ms INTEGER NOT NULL, revision INTEGER NOT NULL, content_hash TEXT NOT NULL,
 reactions_hash TEXT NOT NULL, has_message INTEGER NOT NULL,
 PRIMARY KEY(route_id,source,message_id,stream)
);
CREATE TABLE source_tombstones (
 route_id TEXT NOT NULL, source TEXT NOT NULL, message_id TEXT NOT NULL,
 PRIMARY KEY(route_id,source,message_id)
);
INSERT OR IGNORE INTO source_tombstones(route_id,source,message_id)
 SELECT route_id,source,source_message_id FROM inbox_events i
 WHERE kind='delete' AND route_id IS NOT NULL AND
 (source='rocketchat' OR EXISTS(SELECT 1 FROM outbox_jobs j WHERE j.event_id=i.event_id AND j.target='rocketchat'));
