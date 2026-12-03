CREATE TABLE managed_routes (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1),
 revision INTEGER NOT NULL,
 routes_json BLOB NOT NULL,
 updated_at_ms INTEGER NOT NULL
);
CREATE TABLE route_changes (
 revision INTEGER PRIMARY KEY,
 previous_id TEXT NOT NULL,
 route_id TEXT NOT NULL,
 changed_at_ms INTEGER NOT NULL
);
