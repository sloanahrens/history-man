// Package testdb gives tests a throwaway pgvector Postgres. Docker-backed:
// one container per test binary (started on first use, reaped by the
// testcontainers ryuk sidecar when the binary exits), and a fresh database
// per test cloned from a migrated template, so tests are isolated without
// each paying a container start.
package testdb

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sloanahrens/history-man/internal/store"
)

const (
	image    = "pgvector/pgvector:pg17"
	template = "hm_template"
)

var (
	once    sync.Once
	baseDSN string // the container's admin database; clones are made from here
	initErr error
	seq     atomic.Int64
)

// New returns a Store on a fresh, fully migrated database of its own.
func New(t *testing.T) *store.Store {
	t.Helper()
	return open(t, DSN(t))
}

// NewEmpty returns a Store on a fresh database that has never been migrated.
func NewEmpty(t *testing.T) *store.Store {
	t.Helper()
	return open(t, EmptyDSN(t))
}

// EmptyDSN returns the connection string of a fresh database that has never
// been migrated.
func EmptyDSN(t *testing.T) string {
	t.Helper()
	return create(t, "")
}

// DSN returns the connection string of a fresh, fully migrated database of
// its own — for tests that drive the CLI through config.
func DSN(t *testing.T) string {
	t.Helper()
	return create(t, template)
}

func open(t *testing.T, dsn string) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func start() {
	if err := exec.Command("docker", "info").Run(); err != nil {
		initErr = errSkip{fmt.Errorf("docker unavailable: %w", err)}
		return
	}
	ctx := context.Background()
	c, err := postgres.Run(ctx, image,
		postgres.WithDatabase("hm"), postgres.WithUsername("hm"), postgres.WithPassword("hm"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	if err != nil {
		initErr = fmt.Errorf("start %s: %w", image, err)
		return
	}
	if baseDSN, err = c.ConnectionString(ctx, "sslmode=disable"); err != nil {
		initErr = err
		return
	}
	if err := exec1(ctx, baseDSN, "create database "+template); err != nil {
		initErr = err
		return
	}
	s, err := store.Open(ctx, withDB(baseDSN, template))
	if err != nil {
		initErr = err
		return
	}
	// The template must have no open connections when it is cloned.
	defer s.Close()
	if _, err := s.Migrate(ctx); err != nil {
		initErr = fmt.Errorf("migrate template: %w", err)
	}
}

// create makes a new database (cloned from tmpl when set), drops it when the
// test ends, and returns its DSN.
func create(t *testing.T, tmpl string) string {
	t.Helper()
	once.Do(start)
	if initErr != nil {
		if s, ok := initErr.(errSkip); ok {
			t.Skip(s.Error())
		}
		t.Fatal(initErr)
	}
	name := fmt.Sprintf("hm_t%d", seq.Add(1))
	stmt := "create database " + name
	if tmpl != "" {
		stmt += " template " + tmpl
	}
	ctx := context.Background()
	if err := exec1(ctx, baseDSN, stmt); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Registered before the Store's Close, so it runs after it (LIFO);
		// force covers any connection a test leaked.
		if err := exec1(ctx, baseDSN, "drop database "+name+" with (force)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	return withDB(baseDSN, name)
}

func exec1(ctx context.Context, dsn, sql string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, sql); err != nil {
		return fmt.Errorf("%s: %w", sql, err)
	}
	return nil
}

func withDB(dsn, db string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		panic(err) // testcontainers built this URL
	}
	u.Path = "/" + db
	return u.String()
}

type errSkip struct{ error }
