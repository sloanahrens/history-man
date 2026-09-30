package store_test

import (
	"context"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

// The context query's filters: Beads matches documents that mention any of
// the ids, ExcludePatchIDs drops documents carrying one of the patch ids, and
// both AND with the other fields.
func TestBeadsAndExcludePatchIDsFilters(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	put := func(kind model.Kind, id, meta string) {
		t.Helper()
		d := model.Document{Kind: kind, Rig: "gt", SourceID: id, Title: "dolt " + id, Body: "dolt " + id, ContentHash: id}
		if _, _, err := s.UpsertDocument(ctx, d, []model.Chunk{{Ordinal: 0, Text: "dolt " + id}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Pool().Exec(ctx, `update documents set metadata = metadata || $1::jsonb where source_id = $2`, meta, id); err != nil {
			t.Fatal(err)
		}
	}
	put(model.KindCommit, "c1", `{"beads":["gt-1"]}`)
	put(model.KindCommit, "c2", `{"beads":["gt-2"]}`)
	put(model.KindVerdict, "v1", `{"beads":["gt-1"],"patch_id":"p1"}`)
	put(model.KindVerdict, "v2", `{"patch_id":"p2"}`)
	put(model.KindBead, "b1", `{}`)
	pending, err := s.ChunksMissingEmbedding(ctx, testdb.SeedModel, 0, 100)
	if err != nil || len(pending) != 5 {
		t.Fatalf("%d pending, %v", len(pending), err)
	}
	var cids []int64
	var texts []string
	for _, c := range pending {
		cids, texts = append(cids, c.ID), append(texts, c.Text)
	}
	vecs, _ := testdb.SeedEmbedder().Embed(ctx, texts)
	if err := s.PutEmbeddings(ctx, testdb.SeedModel, testdb.SeedDim, cids, vecs); err != nil {
		t.Fatal(err)
	}
	q, _ := testdb.SeedEmbedder().Embed(ctx, []string{"dolt"})
	kinds := map[byte]model.Kind{'c': model.KindCommit, 'v': model.KindVerdict, 'b': model.KindBead}

	ids := func(f model.Filter) map[string]bool {
		t.Helper()
		byText, err := s.TextTopK(ctx, "dolt", f, 20)
		if err != nil {
			t.Fatal(err)
		}
		byVec, err := s.VectorTopK(ctx, testdb.SeedModel, q[0], f, 20)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for path, got := range map[string][]store.Scored{"text": byText, "vector": byVec} {
			hits, err := s.LoadHits(ctx, chunkIDs(got))
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for _, h := range hits {
				if h.Kind != kinds[h.ID[0]] {
					t.Fatalf("%s: %s has kind %s", path, h.ID, h.Kind)
				}
				seen[h.ID] = true
			}
			if len(out) > 0 && len(seen) != len(out) {
				t.Fatalf("text and vector paths disagree under %+v: %v vs %v", f, out, seen)
			}
			out = seen
		}
		return out
	}
	for name, tc := range map[string]struct {
		f    model.Filter
		want []string
	}{
		"beads":                 {model.Filter{Beads: []string{"gt-1"}}, []string{"c1", "v1"}},
		"beads, any of":         {model.Filter{Beads: []string{"gt-1", "gt-2"}}, []string{"c1", "c2", "v1"}},
		"beads, no match":       {model.Filter{Beads: []string{"gt-9"}}, nil},
		"beads and kind":        {model.Filter{Beads: []string{"gt-1"}, Kinds: []string{"commit"}}, []string{"c1"}},
		"exclude patch":         {model.Filter{ExcludePatchIDs: []string{"p1"}}, []string{"c1", "c2", "v2", "b1"}},
		"exclude keeps no-id":   {model.Filter{ExcludePatchIDs: []string{"p1", "p2"}}, []string{"c1", "c2", "b1"}},
		"exclude and kind":      {model.Filter{ExcludePatchIDs: []string{"p1"}, Kinds: []string{"verdict"}}, []string{"v2"}},
		"exclude, nothing held": {model.Filter{ExcludePatchIDs: []string{"p9"}}, []string{"c1", "c2", "v1", "v2", "b1"}},
	} {
		got := ids(tc.f)
		if len(got) != len(tc.want) {
			t.Fatalf("%s: got %v, want %v", name, got, tc.want)
		}
		for _, id := range tc.want {
			if !got[id] {
				t.Fatalf("%s: got %v, want %v", name, got, tc.want)
			}
		}
	}
}

func TestDocumentsByBead(t *testing.T) {
	s := testdb.New(t)
	testdb.Seed(t, s)
	ctx := context.Background()
	docs, err := s.DocumentsByBead(ctx, "gt-1")
	if err != nil || len(docs) != 1 || docs[0].SourceID != "gt-1" || docs[0].Kind != model.KindBead || docs[0].Title == "" {
		t.Fatalf("%+v %v", docs, err)
	}
	if docs, err = s.DocumentsByBead(ctx, "gt-nope"); err != nil || len(docs) != 0 {
		t.Fatalf("unknown id: %+v %v", docs, err)
	}
	if err := s.Tombstone(ctx, model.KindBead, "gt", "gt-1"); err != nil {
		t.Fatal(err)
	}
	if docs, err = s.DocumentsByBead(ctx, "gt-1"); err != nil || len(docs) != 0 {
		t.Fatalf("a tombstoned bead is not returned: %+v %v", docs, err)
	}
}

func chunkIDs(sc []store.Scored) []int64 {
	out := make([]int64, len(sc))
	for i, s := range sc {
		out[i] = s.ChunkID
	}
	return out
}

// VerdictsByMR loads an MR's live verdicts, newest review first.
func TestVerdictsByMR(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	put := func(id, mr, at string) {
		t.Helper()
		d := model.Document{Kind: model.KindVerdict, Rig: "gt", SourceID: id, Title: "v " + id, Body: "b", ContentHash: id,
			Metadata: model.Metadata{UpdatedAt: at}, Provenance: model.Provenance{Rig: "gt", MR: mr}}
		if _, _, err := s.UpsertDocument(ctx, d, []model.Chunk{{Ordinal: 0, Text: "b"}}); err != nil {
			t.Fatal(err)
		}
	}
	put("gt-wisp-a:old", "gt-wisp-a", "2026-09-01T00:00:00Z")
	put("gt-wisp-a:new", "gt-wisp-a", "2026-09-02T00:00:00Z")
	put("gt-wisp-b:x", "gt-wisp-b", "2026-09-03T00:00:00Z")
	docs, err := s.VerdictsByMR(ctx, "gt-wisp-a")
	if err != nil || len(docs) != 2 || docs[0].SourceID != "gt-wisp-a:new" || docs[1].SourceID != "gt-wisp-a:old" {
		t.Fatalf("%+v %v", docs, err)
	}
	if err := s.Tombstone(ctx, model.KindVerdict, "gt", "gt-wisp-a:new"); err != nil {
		t.Fatal(err)
	}
	if docs, _ = s.VerdictsByMR(ctx, "gt-wisp-a"); len(docs) != 1 {
		t.Fatalf("tombstoned verdicts are not returned: %+v", docs)
	}
	if docs, err = s.VerdictsByMR(ctx, "gt-wisp-none"); err != nil || len(docs) != 0 {
		t.Fatalf("%+v %v", docs, err)
	}
}

// TryLock is a session-level lock: a second holder is refused until the
// first releases it.
func TestTryLock(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	release, ok, err := s.TryLock(ctx, store.SyncLock)
	if err != nil || !ok {
		t.Fatalf("first: %v %v", ok, err)
	}
	if _, ok2, err := s.TryLock(ctx, store.SyncLock); err != nil || ok2 {
		t.Fatalf("second while held: %v %v", ok2, err)
	}
	release()
	release2, ok3, err := s.TryLock(ctx, store.SyncLock)
	if err != nil || !ok3 {
		t.Fatalf("after release: %v %v", ok3, err)
	}
	release2()
}
