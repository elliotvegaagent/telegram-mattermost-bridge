package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/elliotvegaagent/telegram-mattermost-bridge/internal/config"
)

var ErrRouteConflict = errors.New("routes changed; reload before saving")
var ErrRouteBusy = errors.New("route has pending deliveries; wait for its queue to drain")

type RouteCatalog struct {
	Revision int64          `json:"revision"`
	Routes   []config.Route `json:"routes"`
}

// Environment is an initial seed only. Once enabled, the catalog is authoritative.
func (s *Store) LoadRoutes(ctx context.Context, seed []config.Route) (RouteCatalog, error) {
	raw, err := json.Marshal(seed)
	if err != nil {
		return RouteCatalog{}, err
	}
	if _, err = s.db.ExecContext(ctx, "INSERT OR IGNORE INTO managed_routes(singleton,revision,routes_json,updated_at_ms) VALUES(1,1,?,?)", raw, nowMS()); err != nil {
		return RouteCatalog{}, err
	}
	return s.ReadRoutes(ctx)
}
func (s *Store) ReadRoutes(ctx context.Context) (RouteCatalog, error) {
	var c RouteCatalog
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT revision,routes_json FROM managed_routes WHERE singleton=1").Scan(&c.Revision, &raw)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(raw, &c.Routes)
	return c, err
}

// Called after the ingestion and delivery generation has stopped and joined.
// A remap cannot strand queued work or reuse the old conversation identity.
func (s *Store) SaveRoutes(ctx context.Context, expected int64, routes []config.Route, previous string, changed config.Route) (RouteCatalog, error) {
	normalized, err := config.ValidateRoutes(routes)
	if err != nil {
		return RouteCatalog{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RouteCatalog{}, err
	}
	defer tx.Rollback()
	var rev int64
	if err = tx.QueryRowContext(ctx, "SELECT revision FROM managed_routes WHERE singleton=1").Scan(&rev); err != nil {
		return RouteCatalog{}, err
	}
	if rev != expected {
		return RouteCatalog{}, ErrRouteConflict
	}
	if previous != "" && previous != changed.ID {
		var count int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbox_jobs j JOIN inbox_events i ON i.event_id=j.event_id WHERE i.route_id=? AND j.state IN ('queued','retry','delivering')`, previous).Scan(&count); err != nil {
			return RouteCatalog{}, err
		}
		if count > 0 {
			return RouteCatalog{}, ErrRouteBusy
		}
	}
	if changed.StartAtMS > 0 && changed.ID != previous {
		for _, prefix := range []string{"mattermost_checkpoint_ms:", "mattermost_start_ms:", "mattermost_rest_checkpoint_ms:", "rocketchat_start_ms:", "rocketchat_checkpoint_ms:"} {
			_, err = tx.ExecContext(ctx, "INSERT INTO sync_state(key,value,updated_at_ms) VALUES(?,?,?)", prefix+changed.ID, strconv.FormatInt(changed.StartAtMS, 10), nowMS())
			if err != nil {
				return RouteCatalog{}, err
			}
		}
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return RouteCatalog{}, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE managed_routes SET revision=?,routes_json=?,updated_at_ms=? WHERE singleton=1", rev+1, raw, nowMS())
	if err != nil {
		return RouteCatalog{}, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO route_changes(revision,previous_id,route_id,changed_at_ms) VALUES(?,?,?,?)", rev+1, previous, changed.ID, nowMS())
	if err != nil {
		return RouteCatalog{}, err
	}
	if err = tx.Commit(); err != nil {
		return RouteCatalog{}, err
	}
	return RouteCatalog{Revision: rev + 1, Routes: normalized}, nil
}

func (s *Store) ExistingRoutes(ctx context.Context, fallback []config.Route) ([]config.Route, error) {
	c, err := s.ReadRoutes(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return fallback, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read route catalog: %w", err)
	}
	return config.ValidateRoutes(c.Routes)
}
