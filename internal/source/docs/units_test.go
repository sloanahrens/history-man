package docs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/chunk"
	"github.com/sloanahrens/history-man/internal/config"
)

// hm-9bm: units must be byte-for-byte slices of the body, or chunk.Window
// cannot locate a short section's child and windows the head of the body.
func TestUnitsAreSlicesOfBodySoWindowFindsShortSections(t *testing.T) {
	dir := t.TempDir()
	big := strings.Repeat("Filler sentence for the big section. ", 300) // ~11 KB, over MaxParent
	body := "# Guide\n\nintro\n\n## Big Section\n\n" + big + "\n\n## Small Section\n\nthe NEEDLE lives here\n"
	if err := os.WriteFile(filepath.Join(dir, "g.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := Docs{Globs: []string{"*.md"}}.Fetch(context.Background(), config.Root{Name: "r", Path: dir}, "g.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Body) <= chunk.MaxParent {
		t.Fatalf("fixture body %d bytes; must exceed MaxParent %d", len(doc.Body), chunk.MaxParent)
	}
	for _, u := range doc.Units {
		if !strings.Contains(doc.Body, u.Text) {
			t.Fatalf("unit %q is not a slice of the body", u.Provenance.Heading)
		}
	}
	var found bool
	for _, c := range chunk.Split(doc.Units) {
		if !strings.Contains(c.Text, "NEEDLE") {
			continue
		}
		found = true
		w, _ := chunk.Window(doc.Body, c.Text)
		if !strings.Contains(w, "NEEDLE") {
			t.Fatalf("window around the NEEDLE child (%d bytes) does not contain it", len(w))
		}
	}
	if !found {
		t.Fatal("no chunk holds the NEEDLE")
	}
}

// The heading line stays in its unit: it is in the body, and its words are
// what a reader searches for.
func TestSectionUnitsKeepTheirHeadingLine(t *testing.T) {
	doc, err := Docs{Globs: []string{"docs/**/*.md"}}.Fetch(context.Background(), fixture(t), "docs/specs/a.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Units) < 4 {
		t.Fatalf("fixture yields %d units; want intro + 3 sections", len(doc.Units))
	}
	for _, u := range doc.Units[1:] {
		if !strings.HasPrefix(u.Text, "#") {
			t.Fatalf("unit %q text %q does not start at its heading", u.Provenance.Heading, u.Text)
		}
	}
}

// A missing or unreadable root must be an error: an empty listing would make
// sync tombstone every document of the rig.
func TestListOfMissingRootIsAnError(t *testing.T) {
	root := config.Root{Name: "gone", Path: filepath.Join(t.TempDir(), "nope")}
	got, err := Docs{Globs: []string{"*.md"}}.List(context.Background(), root)
	if err == nil {
		t.Fatalf("List of a missing root = %v, nil; want an error", got)
	}
}

// Heading-like lines inside fenced code (a shell comment, a markdown sample)
// are code, not sections.
func TestHeadingsInsideCodeFencesDoNotSplit(t *testing.T) {
	dir := t.TempDir()
	body := "# T\n\n## Real\n\n```bash\n# a shell comment\n## not a section\n```\n\n~~~\n### nor this\n~~~\n\nafter\n"
	if err := os.WriteFile(filepath.Join(dir, "f.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	doc, err := Docs{Globs: []string{"*.md"}}.Fetch(context.Background(), config.Root{Name: "r", Path: dir}, "f.md")
	if err != nil {
		t.Fatal(err)
	}
	last := doc.Units[len(doc.Units)-1]
	if len(doc.Units) != 2 || last.Provenance.Heading != "Real" || !strings.Contains(last.Text, "after") {
		for _, u := range doc.Units {
			t.Logf("unit %q: %q", u.Provenance.Heading, u.Text)
		}
		t.Fatalf("got %d units; want the title then one \"Real\" section holding both fences", len(doc.Units))
	}
}

// The H1 line opens the first unit, so the document title is searchable.
func TestTitleLineOpensTheFirstUnit(t *testing.T) {
	doc, err := Docs{Globs: []string{"docs/**/*.md"}}.Fetch(context.Background(), fixture(t), "docs/specs/a.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(doc.Units[0].Text, "# Spec A\n") || doc.Units[0].Provenance.Heading != "Spec A" {
		t.Fatalf("first unit %q heading %q", doc.Units[0].Text, doc.Units[0].Provenance.Heading)
	}
}
