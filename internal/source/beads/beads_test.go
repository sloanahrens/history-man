package beads

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
)

func fake(t *testing.T) (Beads, config.Root, string) {
	t.Helper()
	wd, _ := os.Getwd()
	log := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("FAKEBD_DIR", filepath.Join(wd, "testdata"))
	t.Setenv("FAKEBD_LOG", log)
	return Beads{BD: filepath.Join(wd, "testdata", "fakebd")}, config.Root{Name: "gastown", Path: "/town/gastown/mayor/rig", IsRig: true}, log
}

func TestListUsesLimitZeroAndAllStatuses(t *testing.T) {
	b, root, log := fake(t)
	ls, err := b.List(context.Background(), root)
	if err != nil || len(ls) != 2 || ls[1].ID != "gt-2" {
		t.Fatalf("%v %v", ls, err)
	}
	argv, _ := os.ReadFile(log)
	for _, want := range []string{"-C /town/gastown/mayor/rig", "list", "--json", "--limit 0", "--status open,in_progress,blocked,deferred,closed"} {
		if !strings.Contains(string(argv), want) {
			t.Fatalf("argv %q lacks %q", argv, want)
		}
	}
}

func TestFetchRendersDocument(t *testing.T) {
	b, root, log := fake(t)
	d, err := b.Fetch(context.Background(), root, "gt-1")
	if err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(log)
	if !strings.Contains(string(argv), "show gt-1 --json --include-comments") {
		t.Fatalf("argv %q", argv)
	}
	if d.Kind != model.KindBead || d.Rig != "gastown" || d.SourceID != "gt-1" || d.Title != "Dolt hang on push" {
		t.Fatalf("%+v", d)
	}
	if d.Metadata.Status != "closed" || d.Metadata.Type != "bug" || *d.Metadata.Priority != 1 || d.Metadata.Labels[0] != "dolt" || d.Metadata.Deps[0] != "gt-0" {
		t.Fatalf("metadata %+v", d.Metadata)
	}
	for _, want := range []string{"Dolt hang on push", "[closed bug P1]", "Root cause", "push completes", "## Notes: Fix", "commit: abc123", "depends on: gt-0"} {
		if !strings.Contains(d.Body, want) {
			t.Fatalf("body lacks %q:\n%s", want, d.Body)
		}
	}
	fields := []string{}
	for _, u := range d.Units {
		fields = append(fields, u.Provenance.Field)
	}
	want := []string{"description", "acceptance", "notes:Log", "notes:Fix", "comment:1"}
	if strings.Join(fields, ",") != strings.Join(want, ",") {
		t.Fatalf("fields %v", fields)
	}
	if d.ContentHash == "" || d.Provenance.ID != "gt-1" || d.SourceUpdatedAt == nil {
		t.Fatalf("%+v", d)
	}
}

func TestRenderHashStableAcrossCalls(t *testing.T) {
	iss := Issue{ID: "x", Title: "t", Description: "d"}
	if Render(iss).ContentHash != Render(iss).ContentHash {
		t.Fatal("hash must be deterministic")
	}
}
