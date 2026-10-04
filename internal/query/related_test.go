package query

import (
	"context"
	"errors"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

func addBead(t *testing.T, d Deps, rig, id, title, text string, deps ...string) {
	t.Helper()
	ctx := context.Background()
	doc := model.Document{Kind: model.KindBead, Rig: rig, SourceID: id, Title: title,
		Body: "# " + title + "\n\n## Description\n\n" + text + "\n\n", ContentHash: id + rig,
		Metadata: model.Metadata{Status: "open", Deps: deps, UpdatedAt: "2026-09-10T00:00:00Z"}, Provenance: model.Provenance{Rig: rig, ID: id}}
	if _, _, err := d.Store.UpsertDocument(ctx, doc, []model.Chunk{{Ordinal: 0, Text: text, Provenance: model.Provenance{Field: "description"}}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := hmsync.EmbedPending(ctx, hmsync.Deps{Store: d.Store, Embedder: d.Embedder, Log: &discard{}}); err != nil {
		t.Fatal(err)
	}
}

type discard struct{}

func (*discard) Write(p []byte) (int, error) { return len(p), nil }

func via(hits []model.Hit) map[string]string {
	m := map[string]string{}
	for _, h := range hits {
		m[h.ID] = h.Via
	}
	return m
}

// Seed: gt-1 "Dolt push hang", gt-2 "Witness idle" (depends on gt-1),
// gt-3 "Dolt orphans". Added: gt-4 "Dolt push retry" depends on gt-1.
func TestRelatedTagsDepAndSemantic(t *testing.T) {
	d := deps(t)
	addBead(t, d, "gt", "gt-4", "Dolt push retry", "retry the dolt push after a hang", "gt-1")
	hits, err := Related(context.Background(), d, "gt-1", "", 6)
	if err != nil {
		t.Fatal(err)
	}
	v := via(hits)
	if _, self := v["gt-1"]; self {
		t.Fatal("self must be excluded")
	}
	// gt-4: neighbour with shared words; gt-3: shares "dolt" only; gt-2:
	// neighbour with no shared words, dropped by MinScore, appended as dep.
	if v["gt-4"] != ViaDepSemantic || v["gt-3"] != ViaSemantic || v["gt-2"] != ViaDep {
		t.Fatalf("%v", v)
	}
	if hits[len(hits)-1].ID != "gt-2" || hits[len(hits)-1].Rank != len(hits) {
		t.Fatalf("dep-only neighbours come last: %+v", hits)
	}
	// A dep-only neighbour was never a rerank candidate: Synthetic, so a
	// consumer can tell it from a degraded (busy) one.
	for _, h := range hits {
		if h.Synthetic != (h.Via == ViaDep) {
			t.Fatalf("synthetic must track dep-only: %+v", h)
		}
	}
}

// A neighbour the limit cut from the semantic hits is still returned, as dep.
func TestRelatedNeighbourCutByLimitComesBackAsDep(t *testing.T) {
	d := deps(t)
	addBead(t, d, "gt", "gt-4", "Dolt push retry", "retry the dolt push after a hang", "gt-1")
	hits, err := Related(context.Background(), d, "gt-1", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	v := via(hits)
	if v["gt-2"] != ViaDep || (v["gt-4"] != ViaDepSemantic && v["gt-4"] != ViaDep) {
		t.Fatalf("%v", v)
	}
}

func TestRelatedAmbiguousAndUnknownBeads(t *testing.T) {
	d := deps(t)
	ctx := context.Background()
	if _, err := Related(ctx, d, "gt-404", "", 6); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown bead: %v", err)
	}
	addBead(t, d, "om", "gt-1", "Other rig's gt-1", "unrelated")
	if _, err := Related(ctx, d, "gt-1", "", 6); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("ambiguous bead: %v", err)
	}
	if _, err := Related(ctx, d, "gt-1", "gt", 6); err != nil {
		t.Fatalf("with --rig: %v", err)
	}
}

func TestDescriptionOfStopsAtNextSectionAndDeps(t *testing.T) {
	body := "# T (x) [open bug P1]\n\n## Description\n\nthe text\n\ndepends on: gt-0\n"
	if got := descriptionOf(body); got != "the text" {
		t.Fatalf("%q", got)
	}
	body = "# T\n\n## Description\n\nfirst\n\n## Acceptance\n\nsecond\n\n"
	if got := descriptionOf(body); got != "first" {
		t.Fatalf("%q", got)
	}
	if got := descriptionOf("# T\n\n## Notes\n\nx\n"); got != "" {
		t.Fatalf("%q", got)
	}
}
