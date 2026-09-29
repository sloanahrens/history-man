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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider/stub"
	"github.com/sloanahrens/history-man/internal/store"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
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
	var c *postgres.PostgresContainer
	var err error
	// go test runs package binaries in parallel and they share one ryuk
	// reaper. A binary that finds the reaper another created but not yet
	// running fails with "wait for reaper ... unexpected container status
	// created"; under host load that window is seconds wide. It closes on
	// its own, so that one error is retried.
	for attempt := 1; ; attempt++ {
		c, err = postgres.Run(ctx, image,
			postgres.WithDatabase("hm"), postgres.WithUsername("hm"), postgres.WithPassword("hm"),
			testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(60*time.Second)))
		if err == nil || attempt == 5 || !strings.Contains(err.Error(), "wait for reaper") {
			break
		}
		time.Sleep(time.Duration(attempt) * time.Second)
	}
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

// SeedModel and SeedDim are the stub embedder Seed embeds with; tests that
// query seeded data use the same.
const (
	SeedModel = "stub"
	SeedDim   = 16
)

// SeedEmbedder is the embedder Seed uses.
func SeedEmbedder() stub.Embedder { return stub.Embedder{Dimension: SeedDim, ModelName: SeedModel} }

// Seed stores three beads in rig "gt" with one description chunk each and
// embeds them with SeedEmbedder, title-prefixed as sync does:
//
//	gt-1 closed dolt     "Dolt push hang"  / "dolt server hang on push lock file"
//	gt-2 open   witness  "Witness idle"    / "witness patrol idle loop"
//	gt-3 open   dolt     "Dolt orphans"    / "dolt cleanup orphan databases"
//
// gt-2 depends on gt-1.
func Seed(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := context.Background()
	docs := []struct {
		id, status, label, title, text string
		deps                           []string
	}{
		{"gt-1", "closed", "dolt", "Dolt push hang", "dolt server hang on push lock file", nil},
		{"gt-2", "open", "witness", "Witness idle", "witness patrol idle loop", []string{"gt-1"}},
		{"gt-3", "open", "dolt", "Dolt orphans", "dolt cleanup orphan databases", nil},
	}
	e := SeedEmbedder()
	for _, d := range docs {
		doc := model.Document{Kind: model.KindBead, Rig: "gt", SourceID: d.id, Title: d.title, Body: "# " + d.title + "\n\n" + d.text + "\n", ContentHash: d.id,
			Metadata:   model.Metadata{Status: d.status, Labels: []string{d.label}, Deps: d.deps, UpdatedAt: "2026-09-10T00:00:00Z"},
			Provenance: model.Provenance{Rig: "gt", ID: d.id}}
		if _, _, err := s.UpsertDocument(ctx, doc, []model.Chunk{{Ordinal: 0, Text: d.text, Provenance: model.Provenance{Field: "description"}}}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ChunksMissingEmbedding(ctx, SeedModel, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		v, _ := e.Embed(ctx, []string{hmsync.EmbedText(r.Title, r.Text)})
		if err := s.PutEmbeddings(ctx, SeedModel, SeedDim, []int64{r.ID}, v); err != nil {
			t.Fatal(err)
		}
	}
}
