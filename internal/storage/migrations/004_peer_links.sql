CREATE TABLE peer_links (
 route_id TEXT NOT NULL, peer_platform TEXT NOT NULL, peer_room TEXT NOT NULL,
 mm_post_id TEXT NOT NULL, peer_message_id TEXT NOT NULL,
 mm_root_id TEXT NOT NULL, peer_root_id TEXT NOT NULL,
 origin TEXT NOT NULL, part_index INTEGER NOT NULL DEFAULT 0,
 UNIQUE(route_id,mm_post_id,peer_message_id)
);
CREATE INDEX peer_links_mm ON peer_links(route_id,mm_post_id);
CREATE INDEX peer_links_peer ON peer_links(route_id,peer_message_id);
CREATE INDEX peer_links_roots ON peer_links(route_id,mm_root_id,peer_root_id);
