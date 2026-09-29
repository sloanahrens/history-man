package store_test

import (
	"context"
	"testing"

	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func TestMigrateCreatesSchemaAndIsIdempotent(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	latest, err := store.LatestSchemaVersion()
	if err != nil || latest < 2 {
		t.Fatalf("latest %d err %v", latest, err)
	}
	v, err := s.SchemaVersion(ctx)
	if err != nil || v != latest {
		t.Fatalf("version %d err %v; want %d", v, err, latest)
	}
	applied, err := s.Migrate(ctx)
	if err != nil || len(applied) != 0 {
		t.Fatalf("second migrate applied %v err %v", applied, err)
	}
	for _, tbl := range []string{"documents", "chunks", "chunk_embeddings", "sync_cursors", "sync_attempts"} {
		var n int
		if err := s.Pool().QueryRow(ctx, `select count(*) from information_schema.tables where table_name=$1`, tbl).Scan(&n); err != nil || n != 1 {
			t.Fatalf("table %s missing (n=%d err=%v)", tbl, n, err)
		}
	}
	var ext int
	if err := s.Pool().QueryRow(ctx, `select count(*) from pg_extension where extname='vector'`).Scan(&ext); err != nil || ext != 1 {
		t.Fatalf("vector extension not installed (n=%d err=%v)", ext, err)
	}
}

// Each testdb.New gets its own database, so one test's rows never show up in
// another's — the property later sync and query tests rely on.
func TestEachTestGetsAnIsolatedDatabase(t *testing.T) {
	ctx := context.Background()
	a, b := testdb.New(t), testdb.New(t)
	if _, err := a.Pool().Exec(ctx, `insert into sync_cursors(source, rig, cursor, ran_at) values ('beads', 'x', '{}', now())`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := b.Pool().QueryRow(ctx, `select count(*) from sync_cursors`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("second database sees %d cursor rows (err %v); want 0", n, err)
	}
}

func TestSchemaVersionIsZeroOnAnEmptyDatabase(t *testing.T) {
	s := testdb.NewEmpty(t)
	v, err := s.SchemaVersion(context.Background())
	if err != nil || v != 0 {
		t.Fatalf("version %d err %v; want 0, nil", v, err)
	}
}
