// Package testdb gives tests a throwaway pgvector Postgres. Docker-backed:
// one container per test binary (started on first use, reaped by the
// testcontainers ryuk sidecar when the binary exits), and a fresh database
// per test cloned from a migrated template, so tests are isolated without
// each paying a container start.
package testdb

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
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
	// The container's database and credentials, which are also the DSN's.
	pgUser     = "hm"
	pgPassword = "hm"
	pgDB       = "hm"
	pgPort     = "5432/tcp"
)

const (
	// startAttempts bounds how many containers start() builds before the
	// package's tests fail; startTimeout is each attempt's readiness wait.
	startAttempts = 3
	startTimeout  = 60 * time.Second
	// portTimeout bounds the wait for pgPort's host mapping once postgres has
	// logged readiness; portPoll is how often the mapping is re-read.
	portTimeout = 20 * time.Second
	portPoll    = 100 * time.Millisecond
)

// retry runs fn up to attempts times, sleeping a growing 2 s, 4 s, ... between
// tries. It returns nil on the first success; otherwise one error naming every
// attempt's cause, so a later sighting has the evidence of all of them.
func retry(attempts int, sleep func(time.Duration), fn func(attempt int) error) error {
	var causes []string
	for attempt := 1; attempt <= attempts; attempt++ {
		err := fn(attempt)
		if err == nil {
			return nil
		}
		causes = append(causes, fmt.Sprintf("attempt %d: %v", attempt, err))
		if attempt < attempts {
			sleep(time.Duration(2*attempt) * time.Second)
		}
	}
	return fmt.Errorf("%d attempts failed: %s", attempts, strings.Join(causes, " | "))
}

// awaitEndpoint polls read until it yields a host:port endpoint, and returns the
// last cause if none appears within timeout.
//
// A container is ready when its wait strategies pass, and start()'s strategy
// watches postgres's log — but on Docker Desktop the port mapping can still be
// unpublished at that instant. Reading it once raced Docker publishing it:
// internal/eval's DSN read straight after readiness failed with port "5432/tcp"
// not found, failing four tests through testdb's sticky initErr (hm-1td, main
// 66acaec8). Polling with a deadline turns that into a short wait, and a mapping
// that never appears into a start failure naming the cause instead of a lookup
// error surfacing from whichever test asked first.
func awaitEndpoint(ctx context.Context, timeout, every time.Duration, read func(context.Context) (string, error)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tick := time.NewTicker(every)
	defer tick.Stop()
	var last error
	for {
		endpoint, err := read(ctx)
		if err == nil && endpoint != "" {
			return endpoint, nil
		}
		if err == nil {
			err = errors.New("empty endpoint")
		}
		last = err
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("no endpoint within %s: %w", timeout, last)
		case <-tick.C:
		}
	}
}

// logTail is a log consumer that keeps the last of a container's output, so a
// start that times out (and whose container the library has already removed)
// still reports what the container was saying.
type logTail struct {
	mu  sync.Mutex
	buf []byte
}

func (l *logTail) Accept(e testcontainers.Log) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, e.Content...)
	if len(l.buf) > 800 {
		l.buf = l.buf[len(l.buf)-800:]
	}
}

func (l *logTail) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.TrimSpace(string(l.buf))
}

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

// dockerProbeErr is the error start() records when probe (docker info) fails.
// Outside CI that is the skip error, so a machine without Docker skips the
// database tests. In CI it is an ordinary error: a runner that lost Docker
// must fail the tests instead of passing the gate with every one skipped.
func dockerProbeErr(probe error, getenv func(string) string) error {
	if probe == nil {
		return nil
	}
	if getenv("GITHUB_ACTIONS") == "true" {
		return fmt.Errorf("container engine unavailable: CI does not skip database tests: %w", probe)
	}
	return errSkip{fmt.Errorf("docker unavailable: %w", probe)}
}

func start() {
	if err := dockerProbeErr(exec.Command("docker", "info").Run(), os.Getenv); err != nil {
		initErr = err
		return
	}
	ctx := context.Background()
	var c *postgres.PostgresContainer
	var hostPort string
	// go test runs package binaries in parallel and they share one ryuk
	// reaper, and a container start can stall (2026-10-04: one start ran past
	// the 60 s readiness wait while another container suite ran beside it).
	// initErr is sticky for the whole package, so one stalled start used to
	// fail every test behind it (41 at once, hm-n74). Any failed start is
	// therefore retried with a fresh container; the error that survives
	// carries each attempt's cause and the container's last log lines.
	err := retry(startAttempts, time.Sleep, func(int) error {
		tail := &logTail{}
		var runErr error
		c, runErr = postgres.Run(ctx, image,
			postgres.WithDatabase(pgDB), postgres.WithUsername(pgUser), postgres.WithPassword(pgPassword),
			testcontainers.WithLogConsumers(tail),
			testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(startTimeout)))
		if runErr == nil {
			// The log strategy proves postgres is up, not that Docker has
			// published the port the host-side DSN dials (hm-1td), so a start is
			// finished only once the mapping is there too — a container whose port
			// never appears is as unusable as one that never started.
			hostPort, runErr = awaitEndpoint(ctx, portTimeout, portPoll, func(ctx context.Context) (string, error) {
				return c.PortEndpoint(ctx, pgPort, "")
			})
			if runErr != nil {
				runErr = fmt.Errorf("%s mapping: %w", pgPort, runErr)
			}
		}
		if runErr != nil {
			if c != nil {
				_ = testcontainers.TerminateContainer(c) // a half-started container must not linger
				c = nil
			}
			runErr = fmt.Errorf("%w; container log tail: %q", runErr, tail.String())
		}
		return runErr
	})
	if err != nil {
		initErr = fmt.Errorf("start %s: %w", image, err)
		return
	}
	// Built from the same constants the container is configured with, rather than
	// c.ConnectionString, which re-reads the mapping this step just waited for —
	// the unchecked read that raced Docker publishing it (hm-1td).
	baseDSN = fmt.Sprintf("postgres://%s:%s@%s/%s?sslmode=disable", pgUser, pgPassword, hostPort, pgDB)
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
