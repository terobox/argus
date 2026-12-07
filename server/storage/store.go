// Package storage wraps the SQLite database behind a small, safe API: schema
// migration, idempotent batch writes, and range queries over the raw (1s)
// sample window.
package storage

import (
	"context"
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// Store is a handle to the SQLite database. It opens a single connection (see
// Open) so all access is serialized through database/sql's pool, which removes
// SQLITE_BUSY contention for this single-process server. WAL mode keeps writes
// durable and the journal small.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the SQLite database at path and verifies it
// is reachable. path may be a filesystem path or ":memory:" for tests.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection = single writer + serialized readers. At argus's scale
	// (hundreds of nodes, 15s batch writes, a few dashboard readers) this is the
	// simplest correct configuration and avoids SQLITE_BUSY entirely. If read
	// concurrency ever becomes a bottleneck, raise this alongside WAL; do not do
	// so before downsampling/retention jobs are understood to be write-safe.
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	return &Store{db: db}, nil
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// Ping reports whether the database is still reachable. It backs the
// unauthenticated /healthz endpoint used by the deploy health check.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Migrate applies all pending schema migrations. It is idempotent.
func (s *Store) Migrate(ctx context.Context) error {
	for _, stmt := range migrations {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	// ALTER TABLE ADD COLUMN is not idempotent, so additive column migrations are
	// guarded by a PRAGMA table_info check below instead of living in `migrations`.
	if err := s.ensureColumn(ctx, "nodes", "tags",
		`ALTER TABLE nodes ADD COLUMN tags TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "nodes", "monthly_cost",
		`ALTER TABLE nodes ADD COLUMN monthly_cost REAL`); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "alert_state", "reminders",
		`ALTER TABLE alert_state ADD COLUMN reminders INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	// Monitors are soft-deleted: deleted_at is 0 for a live monitor and the
	// unix time of deletion otherwise.
	if err := s.ensureColumn(ctx, "monitors", "deleted_at",
		`ALTER TABLE monitors ADD COLUMN deleted_at INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	// Sessions record where they were created so the dashboard can tell devices
	// apart; sessions that predate the columns simply show as unknown.
	if err := s.ensureColumn(ctx, "sessions", "ip",
		`ALTER TABLE sessions ADD COLUMN ip TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "sessions", "user_agent",
		`ALTER TABLE sessions ADD COLUMN user_agent TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	return nil
}

// ensureColumn adds column to table via ddl if it is not already present, so the
// migration is safe to run on every startup. table and column are internal
// constants, never user input.
func (s *Store) ensureColumn(ctx context.Context, table, column, ddl string) error {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return fmt.Errorf("inspect %s: %w", table, err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			cid         int
			name, typ   string
			notNull, pk int
			dflt        sql.NullString
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("inspect %s: %w", table, err)
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("add column %s.%s: %w", table, column, err)
	}
	return nil
}

// dsn builds a modernc.org/sqlite connection string that enables WAL, a
// busy timeout so transient lock contention retries instead of erroring, and
// synchronous=NORMAL for a good durability/latency tradeoff. Note: if path
// contains characters that are special in a DSN (space, '?', '&'), it must be
// percent-encoded by the caller; production paths like
// /srv/app/argus/server/shared/data/argus.db are fine as-is.
func dsn(path string) string {
	return "file:" + path +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(ON)"
}
