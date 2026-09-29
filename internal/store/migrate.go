package store

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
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
	defer func() {
		// A connection that failed to unlock would go back to the pool still
		// holding the lock and block every later Migrate; close it instead.
		if _, err := conn.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock($1)`, lockKey); err != nil {
			conn.Conn().Close(context.WithoutCancel(ctx))
		}
	}()

	if _, err := conn.Exec(ctx, `create table if not exists schema_migrations (version int primary key, applied_at timestamptz not null default now())`); err != nil {
		return nil, err
	}
	current, err := schemaVersion(ctx, conn)
	if err != nil {
		return nil, err
	}
	pending, err := pendingMigrations(migrations, current)
	if err != nil {
		return nil, err
	}
	var applied []int
	for _, m := range pending {
		v := m.version
		sqlb, err := migrations.ReadFile("migrations/" + m.name)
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

type migration struct {
	version int
	name    string
}

// pendingMigrations validates every embedded file name before anything is
// applied, so a misnamed file fails the run up front rather than midway.
func pendingMigrations(fsys fs.FS, current int) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, err
	}
	var all []migration
	seen := map[int]string{}
	for _, e := range entries {
		v, err := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("bad migration name %q: want NNNN_name.sql", e.Name())
		}
		if prev, dup := seen[v]; dup {
			return nil, fmt.Errorf("migrations %q and %q share version %d", prev, e.Name(), v)
		}
		seen[v] = e.Name()
		all = append(all, migration{v, e.Name()})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].version < all[j].version })
	var pending []migration
	for _, m := range all {
		if m.version > current {
			pending = append(pending, m)
		}
	}
	return pending, nil
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// SchemaVersion is the highest applied migration, or 0 on a database that
// has never been migrated.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	return schemaVersion(ctx, s.pool)
}

func schemaVersion(ctx context.Context, q querier) (int, error) {
	var exists bool
	if err := q.QueryRow(ctx, `select to_regclass('schema_migrations') is not null`).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	var v *int
	if err := q.QueryRow(ctx, `select max(version) from schema_migrations`).Scan(&v); err != nil {
		return 0, err
	}
	if v == nil {
		return 0, nil
	}
	return *v, nil
}
