package storage

import (
	"context"
	"os"
	"testing"
)

// An opt-in upgrade check for a BACKUP, never the active database. No network
// adapters run and no messages are sent. Ordinary go test skips this fixture.
func TestUpgradeBackupPreservesDeliveryState(t *testing.T) {
	path := os.Getenv("BRIDGE_UPGRADE_BACKUP")
	if path == "" {
		t.Skip("backup fixture not configured")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	tables := []string{"inbox_events", "outbox_jobs", "peer_links", "message_links", "reaction_state"}
	before := map[string]int{}
	for _, table := range tables {
		var exists int
		if err = s.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists == 0 {
			continue
		}
		var n int
		if err = s.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		before[table] = n
	}
	offset, err := s.GetState(ctx, "telegram_offset", "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for table := range before {
		var n int
		s.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n)
		if n != before[table] {
			t.Fatalf("migration changed %s rows", table)
		}
	}
	if got, _ := s.GetState(ctx, "telegram_offset", ""); got != offset {
		t.Fatal("migration reset Telegram offset")
	}
	var check string
	if err = s.db.QueryRow("PRAGMA integrity_check").Scan(&check); err != nil || check != "ok" {
		t.Fatal("integrity check failed", err)
	}
	var versions int
	s.db.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&versions)
	t.Logf("Upgrade validated: %d migrations; delivery counts and offset unchanged", versions)
}
