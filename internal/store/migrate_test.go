package store

import (
	"testing"
	"testing/fstest"
)

func TestPendingMigrationsOrdersAndSkipsApplied(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/0002_b.sql": {},
		"migrations/0010_c.sql": {},
		"migrations/0001_a.sql": {},
	}
	got, err := pendingMigrations(fsys, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].version != 2 || got[1].version != 10 {
		t.Fatalf("pending = %+v, want versions [2 10]", got)
	}
}

// A bad name must fail before anything is applied, not after the migrations
// that sort ahead of it have committed.
func TestPendingMigrationsRejectsBadNamesUpFront(t *testing.T) {
	for name, fsys := range map[string]fstest.MapFS{
		"unnumbered": {"migrations/0001_a.sql": {}, "migrations/notes.sql": {}},
		"zero":       {"migrations/0000_a.sql": {}},
		"duplicate":  {"migrations/0001_a.sql": {}, "migrations/0001_b.sql": {}},
	} {
		if got, err := pendingMigrations(fsys, 0); err == nil {
			t.Errorf("%s: pending = %+v, want an error", name, got)
		}
	}
}

func TestEmbeddedMigrationsAreWellFormed(t *testing.T) {
	got, err := pendingMigrations(migrations, 0)
	if err != nil || len(got) == 0 || got[0].version != 1 {
		t.Fatalf("pending = %+v err %v", got, err)
	}
}
