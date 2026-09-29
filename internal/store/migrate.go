package store

import (
	"context"
	"embed"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrate applies every migrations/NNNN_*.sql whose NNNN is above the
// recorded schema version, in order, each in its own transaction. A
// session-level advisory lock serialises concurrent callers (`hm up` racing
// a sync), so two processes never apply the same migration.
func (s *Store) Migrate(ctx context.Context) ([]int, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	const lockKey = 0x686d6d6967 // "hmmig"
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1)`, lockKey); err != nil {
		return nil, err
	}
	defer conn.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock($1)`, lockKey)

	if _, err := conn.Exec(ctx, `create table if not exists schema_migrations (version int primary key, applied_at timestamptz not null default now())`); err != nil {
		return nil, err
	}
	current, err := s.SchemaVersion(ctx)
	if err != nil {
		return nil, err
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var applied []int
	for _, e := range entries {
		v, err := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
		if err != nil {
			return applied, fmt.Errorf("bad migration name %q", e.Name())
		}
		if v <= current {
			continue
		}
		sqlb, err := migrations.ReadFile("migrations/" + e.Name())
		if err != nil {
			return applied, err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return applied, err
		}
		if _, err := tx.Exec(ctx, string(sqlb)); err != nil {
			tx.Rollback(ctx)
			return applied, fmt.Errorf("migration %d: %w", v, err)
		}
		if _, err := tx.Exec(ctx, `insert into schema_migrations(version) values ($1)`, v); err != nil {
			tx.Rollback(ctx)
			return applied, fmt.Errorf("migration %d: record version: %w", v, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return applied, fmt.Errorf("migration %d: commit: %w", v, err)
		}
		applied = append(applied, v)
	}
	return applied, nil
}

// SchemaVersion is the highest applied migration, or 0 on a database that
// has never been migrated.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `select to_regclass('schema_migrations') is not null`).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	var v *int
	if err := s.pool.QueryRow(ctx, `select max(version) from schema_migrations`).Scan(&v); err != nil {
		return 0, err
	}
	if v == nil {
		return 0, nil
	}
	return *v, nil
}
