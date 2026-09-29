package status

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func input(s *store.Store) Input {
	cfg := config.Default()
	cfg.Embed = config.Provider{Provider: "stub", Model: "stub", Dim: 2}
	cfg.Rerank = config.Provider{Provider: "stub"} // both stub: no network in tests
	return Input{Store: s, Config: cfg, Roots: []config.Root{{Name: "gt"}}, Sources: []string{"beads"},
		Model: "stub", Client: &http.Client{Timeout: time.Second}}
}

func seed(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := context.Background()
	d := model.Document{Kind: model.KindBead, Rig: "gt", SourceID: "gt-1", Title: "t", Body: "b", ContentHash: "h"}
	if _, _, err := s.UpsertDocument(ctx, d, []model.Chunk{{Ordinal: 0, Text: "a"}, {Ordinal: 1, Text: "b"}, {Ordinal: 2, Text: "c"}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ChunksMissingEmbedding(ctx, "stub", 0, 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("%v %v", rows, err)
	}
	if err := s.PutEmbeddings(ctx, "stub", 2, []int64{rows[0].ID, rows[1].ID}, [][]float32{{1, 0}, {0, 1}}); err != nil {
		t.Fatal(err)
	}
}

func TestStatusReportsStalenessAndStaleModelChunks(t *testing.T) {
	s := testdb.New(t)
	seed(t, s)
	ctx := context.Background()
	now := time.Now()
	s.PutCursor(ctx, "beads", "gt", store.Cursor{IDs: map[string]time.Time{}, Failed: []string{"gt-2"}, RanAt: now.Add(-time.Hour)})
	r, err := Collect(ctx, input(s), now)
	if err != nil {
		t.Fatal(err)
	}
	if r.DB != "ok" || r.SchemaVersion != 1 || r.Chunks != 3 || r.Embedded["stub"] != 2 || r.StaleModelChunks != 1 || r.IndexPresent {
		t.Fatalf("%+v", r)
	}
	if len(r.Sources) != 1 || !r.Sources[0].Stale || r.Sources[0].FetchFailed != 1 || r.Sources[0].Documents != 1 || r.Healthy {
		t.Fatalf("1h old cursor with 15m interval must be stale: %+v", r.Sources)
	}
	s.PutCursor(ctx, "beads", "gt", store.Cursor{IDs: map[string]time.Time{}, RanAt: now})
	if r, _ = Collect(ctx, input(s), now); !r.Healthy {
		t.Fatalf("fresh cursor, stub runtimes: want healthy, got %+v", r.Problems)
	}
}

// A configured rig that never synced is visible; it is stale only once
// something else has synced (it is then failing every run).
func TestNeverSyncedRigIsListedAndStaleOnceOthersSync(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	in := input(s)
	in.Roots = []config.Root{{Name: "gt"}, {Name: "om"}}
	r, _ := Collect(ctx, in, time.Now())
	if len(r.Sources) != 2 || r.Sources[1].LastSync != nil || r.Sources[1].Stale || !r.Healthy {
		t.Fatalf("fresh install: %+v %v", r.Sources, r.Problems)
	}
	s.PutCursor(ctx, "beads", "gt", store.Cursor{RanAt: time.Now()})
	r, _ = Collect(ctx, in, time.Now())
	if !r.Sources[1].Stale || r.Healthy {
		t.Fatalf("om never synced while gt did: %+v", r.Sources)
	}
}

func TestUnreachableDBIsAReportNotAnError(t *testing.T) {
	in := input(nil)
	in.DBErr = errors.New("connection refused")
	r, err := Collect(context.Background(), in, time.Now())
	if err != nil || r.DB != "connection refused" || r.Healthy || len(r.Sources) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestUnmigratedDBIsUnhealthy(t *testing.T) {
	r, err := Collect(context.Background(), input(testdb.NewEmpty(t)), time.Now())
	if err != nil || r.SchemaVersion != 0 || r.Healthy {
		t.Fatalf("%+v %v", r, err)
	}
}
