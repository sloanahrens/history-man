package beads

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/chunk"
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

func TestListKeepsRows(t *testing.T) {
	b, root := fakeAt(t, map[string]string{"list.json": `[{"id":"gt-1","updated_at":"2026-09-10T10:00:00Z","notes":"n1"},` +
		`{"id":"gt-2","updated_at":"2026-09-11T10:00:00Z","notes":"n2"}]`})
	b.Listings = &Listings{}
	ls, err := b.List(context.Background(), root)
	if err != nil || len(ls) != 2 || ls[0].ID != "gt-1" || ls[1].ID != "gt-2" ||
		ls[0].UpdatedAt.Format(time.RFC3339) != "2026-09-10T10:00:00Z" ||
		ls[1].UpdatedAt.Format(time.RFC3339) != "2026-09-11T10:00:00Z" {
		t.Fatalf("listing %v err %v", ls, err)
	}
	rows, ok := b.Listings.Rows(root.BeadsWorkDir())
	if !ok || len(rows) != 2 || rows[0].ID != "gt-1" || rows[0].Notes != "n1" || rows[0].UpdatedAt.Format(time.RFC3339) != "2026-09-10T10:00:00Z" ||
		rows[1].ID != "gt-2" || rows[1].Notes != "n2" || rows[1].UpdatedAt.Format(time.RFC3339) != "2026-09-11T10:00:00Z" {
		t.Fatalf("rows %v ok=%v", rows, ok)
	}
}

func TestFailedListingStoresNothing(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"bd failure": nil, "bad JSON": {"list.json": `[{"id":`},
	} {
		t.Run(name, func(t *testing.T) {
			b, root := fakeAt(t, files)
			b.Listings = &Listings{}
			if _, err := b.List(context.Background(), root); err == nil {
				t.Fatal("List must fail")
			}
			if rows, ok := b.Listings.Rows(root.BeadsWorkDir()); ok {
				t.Fatalf("stored %v after a failed listing", rows)
			}
		})
	}
}

func TestNilListingsListsAsBefore(t *testing.T) {
	b, root := fakeAt(t, map[string]string{"list.json": `[{"id":"gt-1","updated_at":"2026-09-10T10:00:00Z"}]`})
	if ls, err := b.List(context.Background(), root); err != nil || len(ls) != 1 || ls[0].ID != "gt-1" {
		t.Fatalf("%v %v", ls, err)
	}
}

func TestListUsesLimitZeroAndAllStatuses(t *testing.T) {
	b, root, log := fake(t)
	ls, err := b.List(context.Background(), root)
	if err != nil || len(ls) != 2 || ls[1].ID != "gt-2" {
		t.Fatalf("%v %v", ls, err)
	}
	argv, _ := os.ReadFile(log)
	for _, want := range []string{"-C /town/gastown/mayor/rig", "list", "--json", "--limit 0", "--all"} {
		if !strings.Contains(string(argv), want) {
			t.Fatalf("argv %q lacks %q", argv, want)
		}
	}
}

// Sync tombstones every stored id a listing omits, so a listing that filters
// by status deletes the beads of every status it leaves out: hooked for the
// life of a polecat session, pinned indefinitely, and any status a town
// configures. List therefore asks for everything with --all and passes no
// --status at all, so no hardcoded snapshot of bd's statuses can go stale. The
// fake answers its fixture whatever it is asked, so the recorded request is
// what holds List to this.
func TestListAsksForEveryStatusAndNeverFiltersByStatus(t *testing.T) {
	b, root := fakeAt(t, map[string]string{
		"list.json": `[{"id":"gt-hooked","status":"hooked","updated_at":"2026-09-10T10:00:00Z"},` +
			`{"id":"gt-pinned","status":"pinned","updated_at":"2026-09-11T10:00:00Z"}]`,
	})
	log := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("FAKEBD_LOG", log)
	ls, err := b.List(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if len(ls) != 2 || ls[0].ID != "gt-hooked" || ls[1].ID != "gt-pinned" {
		t.Fatalf("listing %v; want the hooked and the pinned bead", ls)
	}
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(argv))
	if !slices.Contains(fields, "--all") {
		t.Fatalf("bd was called as %q; the listing must ask for every status with --all", argv)
	}
	for _, f := range fields {
		if f == "--status" || strings.HasPrefix(f, "--status=") || f == "-s" {
			t.Fatalf("bd was called as %q; a --status filter drops the beads of every status it leaves out", argv)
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
	want := []string{"title", "description", "acceptance", "notes:Log", "notes:Fix", "comment:1"}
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

// fakeAt points the fake bd at a fresh fixture dir holding files, so a test can
// shape exactly what bd prints — an empty payload, invalid JSON, a missing file
// — without disturbing the shared testdata/ the happy-path tests read.
func fakeAt(t *testing.T, files map[string]string) (Beads, config.Root) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(t.TempDir(), "argv.log")
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKEBD_DIR", dir)
	t.Setenv("FAKEBD_LOG", log)
	return Beads{BD: filepath.Join(wd, "testdata", "fakebd")},
		config.Root{Name: "gastown", Path: "/town/gastown/mayor/rig", IsRig: true}
}

// bd writes Dolt timestamps, and List decodes updated_at through encoding/json,
// whose time.Time accepts fractional seconds. Render must accept them too, or a
// bead whose only change is a sub-second timestamp lists as changed, fetches
// fine, and then stores SourceUpdatedAt == nil — silently dropping the value
// that cursor ordering and staleness depend on.
func TestFetchKeepsFractionalSecondUpdatedAt(t *testing.T) {
	b, root := fakeAt(t, map[string]string{
		"show_gt-frac.json": `[{"id":"gt-frac","title":"T","status":"closed","issue_type":"bug",
			"priority":1,"description":"d","created_at":"2026-09-01T00:00:00Z",
			"updated_at":"2026-09-10T10:00:00.123456Z"}]`,
	})
	d, err := b.Fetch(context.Background(), root, "gt-frac")
	if err != nil {
		t.Fatal(err)
	}
	if d.SourceUpdatedAt == nil {
		t.Fatal("SourceUpdatedAt is nil for a fractional-second updated_at")
	}
	want := time.Date(2026, 9, 10, 10, 0, 0, 123456000, time.UTC)
	if !d.SourceUpdatedAt.Equal(want) {
		t.Fatalf("SourceUpdatedAt = %s, want %s", d.SourceUpdatedAt, want)
	}
	if d.Metadata.UpdatedAt != "2026-09-10T10:00:00.123456Z" {
		t.Fatalf("Metadata.UpdatedAt = %q", d.Metadata.UpdatedAt)
	}
}

// An updated_at that is present but unparseable must fail the fetch: storing a
// document with SourceUpdatedAt == nil loses it for every later reader.
func TestFetchRejectsUnparseableUpdatedAt(t *testing.T) {
	b, root := fakeAt(t, map[string]string{
		"show_gt-badtime.json": `[{"id":"gt-badtime","title":"T","status":"open","issue_type":"task",
			"priority":2,"description":"d","updated_at":"2026-09-10 10:00:00"}]`,
	})
	if _, err := b.Fetch(context.Background(), root, "gt-badtime"); err == nil {
		t.Fatal("an unparseable updated_at must be an error, not a nil SourceUpdatedAt")
	}
}

// bd exiting non-zero (here: the fixture file the fake reads is absent, which
// set -e turns into exit 1) must surface as an error, never as an empty success.
func TestListPropagatesBDExitError(t *testing.T) {
	b, root := fakeAt(t, nil)
	if _, err := b.List(context.Background(), root); err == nil {
		t.Fatal("a failing bd must be an error, not an empty listing")
	}
}

func TestFetchPropagatesBDExitError(t *testing.T) {
	b, root := fakeAt(t, nil)
	if _, err := b.Fetch(context.Background(), root, "gt-1"); err == nil {
		t.Fatal("a failing bd must be an error, not an empty document")
	}
}

func TestListRejectsBadJSON(t *testing.T) {
	b, root := fakeAt(t, map[string]string{"list.json": `[{"id":`})
	if _, err := b.List(context.Background(), root); err == nil {
		t.Fatal("invalid list JSON must be an error")
	}
}

// An empty array (or a null payload) is a valid answer that names no bead. It
// must be reported as such: "bad json (<nil>)" sends a reader hunting for a
// parse bug that does not exist.
func TestFetchEmptyShowResultIsNotBadJSON(t *testing.T) {
	b, root := fakeAt(t, map[string]string{"show_gt-none.json": `[]`})
	_, err := b.Fetch(context.Background(), root, "gt-none")
	if err == nil {
		t.Fatal("an empty show result must be an error")
	}
	if strings.Contains(err.Error(), "bad json") {
		t.Fatalf("an empty result is not a decode failure: %v", err)
	}
	if !strings.Contains(err.Error(), "gt-none") {
		t.Fatalf("error must name the bead: %v", err)
	}
}

func TestFetchNullShowResultErrors(t *testing.T) {
	b, root := fakeAt(t, map[string]string{"show_gt-null.json": `null`})
	_, err := b.Fetch(context.Background(), root, "gt-null")
	if err == nil {
		t.Fatal("a null show result must be an error, not a nil slice accepted as success")
	}
	if strings.Contains(err.Error(), "bad json") {
		t.Fatalf("null is valid JSON; the error must not claim a decode failure: %v", err)
	}
}

func TestFetchReportsBadJSON(t *testing.T) {
	b, root := fakeAt(t, map[string]string{"show_gt-broken.json": `[{"id":`})
	_, err := b.Fetch(context.Background(), root, "gt-broken")
	if err == nil {
		t.Fatal("invalid show JSON must be an error")
	}
	if !strings.Contains(err.Error(), "bad json") {
		t.Fatalf("a decode failure must say so: %v", err)
	}
}

// Design §Document model and chunker: recall returns the window around the
// matching child, and chunk.Window locates a child by exact, then
// whitespace-collapsed, substring match. So a unit's text must be a slice of
// the parent body: anything the body does not contain — a title prefix, say —
// leaves locate at (0, false) and the window becomes the head of the body.
// That is the common case for short units (a comment, a small notes section),
// whose single piece always keeps the prefix; the oversized description here
// only pushes the body past MaxParent so windowing engages at all.
func TestUnitsAreSlicesOfParentBodySoWindowFindsThem(t *testing.T) {
	needle := "NEEDLE the lock file was stale."
	d := Render(Issue{
		ID: "gt-big", Title: "Dolt hang on push", Status: "closed", IssueType: "bug", Priority: 1,
		Description: strings.Repeat("The push hung for hours. ", 400),
		Notes:       "## Log\n\n" + needle + "\n",
		UpdatedAt:   "2026-09-10T10:00:00Z",
	})
	if len(d.Body) <= chunk.MaxParent {
		t.Fatalf("fixture body is %d bytes; it must exceed MaxParent=%d to exercise windowing", len(d.Body), chunk.MaxParent)
	}
	for _, u := range d.Units {
		if !strings.Contains(d.Body, u.Text) {
			t.Errorf("unit %q is not a slice of the parent body, so Window cannot locate it", u.Provenance.Field)
		}
	}
	for _, c := range chunk.Split(d.Units) {
		if !strings.Contains(c.Text, needle) {
			continue
		}
		w, truncated := chunk.Window(d.Body, c.Text)
		if !truncated {
			t.Fatal("a body over MaxParent must come back truncated")
		}
		if !strings.Contains(w, needle) {
			t.Fatal("window fell back to the head of the body instead of the section that matched")
		}
		return
	}
	t.Fatal("no child contained the needle")
}

// A bead with nothing but a title must still yield a unit, or it has no
// chunk and no query can ever return it; and the header unit is what puts
// title words into full-text search at all.
func TestTitleOnlyBeadHasAHeaderUnit(t *testing.T) {
	d := Render(Issue{ID: "gt-9", Title: "Refinery drops MRs on restart", Status: "open", IssueType: "bug", Priority: 1, UpdatedAt: "2026-09-10T10:00:00Z"})
	if len(d.Units) != 1 || d.Units[0].Provenance.Field != "title" {
		t.Fatalf("units %+v; want one title unit", d.Units)
	}
	if !strings.Contains(d.Units[0].Text, "Refinery drops MRs on restart") || !strings.Contains(d.Body, d.Units[0].Text) {
		t.Fatalf("header unit %q must hold the title and be a slice of the body", d.Units[0].Text)
	}
}

// Dispatch and agent-state bookkeeping lines are dropped from rendered text;
// a landing record and commit links are history and stay.
func TestRenderDropsDispatchBoilerplate(t *testing.T) {
	desc := "attached_molecule: [deleted:gt-wisp-1k3]\n" +
		"attached_formula: mol-polecat-work\n" +
		"attached_at: 2026-09-30T07:48:31Z\n" +
		`attached_vars: ["feature=Witness restarts a polecat","issue=gt-obbx2"]` + "\n" +
		"dispatched_by: unknown\n" +
		`formula_vars: ["feature=Witness restarts a polecat"]` + "\n" +
		"convoy_id: hq-cv-123\n" +
		"hook_bead: gt-x\nagent_state: idle\n" +
		"\nThe witness restarts a finished polecat.\n\n" +
		"LANDING RECORD\nlanded_commit: 32459949\nom_verdict: approve\n" +
		"commit: 909063e — editorial: carry the finding detail"
	d := Render(Issue{ID: "gt-obbx2", Title: "Witness restarts a polecat", Status: "closed", Description: desc})
	for _, gone := range []string{"attached_", "formula_vars", "dispatched_by", "convoy_id", "hook_bead", "agent_state"} {
		if strings.Contains(d.Body, gone) {
			t.Fatalf("%q survived:\n%s", gone, d.Body)
		}
	}
	for _, kept := range []string{"The witness restarts a finished polecat.", "landed_commit: 32459949", "om_verdict: approve", "commit: 909063e"} {
		if !strings.Contains(d.Body, kept) {
			t.Fatalf("%q dropped:\n%s", kept, d.Body)
		}
	}
	for _, u := range d.Units {
		if !strings.Contains(d.Body, u.Text) {
			t.Fatalf("a unit is not a slice of the body: %q", u.Text)
		}
	}
}

// A description that is all bookkeeping leaves no description section.
func TestRenderAllBoilerplateDescriptionIsEmpty(t *testing.T) {
	d := Render(Issue{ID: "gt-1", Title: "t", Description: "attached_molecule: x\nattached_formula: y\n"})
	if strings.Contains(d.Body, "## Description") {
		t.Fatalf("%s", d.Body)
	}
}

func TestRenderKeepsBookkeepingQuotedInComments(t *testing.T) {
	d := Render(Issue{ID: "gt-1", Title: "t", Description: "real text",
		Comments: []Comment{{Author: "a", CreatedAt: "2026-09-30", Text: "the scan read\nactive_mr: gt-123\nfrom the agent bead"}}})
	if !strings.Contains(d.Body, "active_mr: gt-123") {
		t.Fatalf("a quoted line in a comment must stay:\n%s", d.Body)
	}
}

// bd runs in the directory that holds a rig's store. A rig whose <rig>/.beads
// holds metadata.json and no redirect keeps its store at the rig root, so bd
// runs there; a redirected rig keeps it elsewhere, so bd runs in Path. A failing
// call names the directory it ran in.
func TestListUsesRigRootForARootStyleRig(t *testing.T) {
	for _, tc := range []struct {
		name     string
		redirect bool
		wantRoot bool
	}{
		{"root style", false, true},
		{"redirected", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, root := fakeAt(t, map[string]string{
				"list.json": `[{"id":"gt-1","updated_at":"2026-09-10T10:00:00Z"}]`,
			})
			rigRoot := filepath.Join(t.TempDir(), "gastown")
			if err := os.MkdirAll(filepath.Join(rigRoot, ".beads"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(rigRoot, ".beads", "metadata.json"), []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.redirect {
				if err := os.WriteFile(filepath.Join(rigRoot, ".beads", "redirect"), []byte("../elsewhere\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			root.Path = filepath.Join(rigRoot, "mayor", "rig")
			want := root.Path
			if tc.wantRoot {
				want = rigRoot
			}
			log := filepath.Join(t.TempDir(), "argv.log")
			t.Setenv("FAKEBD_LOG", log)
			if _, err := b.List(context.Background(), root); err != nil {
				t.Fatal(err)
			}
			argv, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(argv), "-C "+want+" ") {
				t.Fatalf("bd was called as %q; want -C %s", argv, want)
			}
			t.Setenv("FAKEBD_DIR", t.TempDir())
			if _, err := b.List(context.Background(), root); err == nil || !strings.Contains(err.Error(), "in "+want) {
				t.Fatalf("a failing bd must name %s: %v", want, err)
			}
		})
	}
}
