package verdicts

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/source/beads"
)

// beadNotes is a `bd list --json` row carrying one testdata note, verbatim
// from the real bead that produced it.
func beadNotes(t *testing.T, id, updated string) beadRow {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", id+".notes"))
	if err != nil {
		t.Fatal(err)
	}
	return beadRow{ID: id, UpdatedAt: updated, Notes: string(b)}
}

// fakeBD answers the source's bd list from rows, through the fake binary the
// beads tests use, and returns it to hand Verdicts.BD.
func fakeBD(t *testing.T, rows ...beadRow) string {
	t.Helper()
	dir := t.TempDir()
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "list.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKEBD_DIR", dir)
	return fakeBDBin(t)
}

// fakeBDBody answers the source's bd list with body verbatim, so a test can
// choose the shape bd prints — the bare payload, or the schema_version
// envelope the bd of be-bxjn wraps it in.
func fakeBDBody(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "list.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKEBD_DIR", dir)
	return fakeBDBin(t)
}

// fakeBDBin is the fake bd alone: the caller owns what it answers from.
func fakeBDBin(t *testing.T) string {
	t.Helper()
	wd, _ := os.Getwd()
	return filepath.Join(wd, "..", "beads", "testdata", "fakebd")
}

const (
	// gt-xiw7o's notes, and the reviews land recorded in them.
	xiwRejection = "gt-xiw7o:2d0d7daee2915d57c4439aaef3cf59d57cf11440"
	xiwLanding   = "landed:8e24639e2f2ab0c9c64377c80a9a3eecd2aa3fe4"
)

// A work bead's notes yield one verdict per review land recorded: here the
// rejection of one head and the landing of the head that replaced it. Each
// carries the kind and metadata a git-note verdict carries, so the searches
// that find historical verdicts find these too.
func TestBeadNotesYieldOneVerdictPerReview(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	r.publish()
	v := &Verdicts{BD: fakeBD(t, beadNotes(t, "gt-xiw7o", "2026-10-02T22:01:24Z"))}

	ctx := context.Background()
	got := ids(t, v, r.root())
	if len(got) != 2 {
		t.Fatalf("listing %v; want the rejection and the landing", got)
	}
	want := time.Date(2026, 10, 2, 22, 1, 24, 0, time.UTC)
	for _, id := range []string{xiwRejection, xiwLanding} {
		if !got[id].Equal(want) {
			t.Fatalf("listing %v; %s wants the bead's updated_at %v", got, id, want)
		}
	}

	d, err := v.Fetch(ctx, r.root(), xiwRejection)
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != model.KindVerdict || d.Rig != "gastown" || d.SourceID != xiwRejection {
		t.Fatalf("%+v", d)
	}
	if d.Title != "om request_changes 0.5: Stall verdict false-alarms on correctly declined candidates (+4 more) — gastown gt-xiw7o (attempt 1)" {
		t.Fatalf("title %q", d.Title)
	}
	if len(d.Units) != 7 { // header, reason, 5 findings
		t.Fatalf("units %d; want header + reason + 5 findings", len(d.Units))
	}
	if d.Units[1].Provenance.Field != "reason" || d.Units[2].Provenance.FindingID != "b64ebaf892e4" {
		t.Fatalf("unit provenance %+v %+v", d.Units[1], d.Units[2])
	}
	if !strings.Contains(d.Units[2].Text, "[major] internal/townhealth/townhealth.go:825 — Stall verdict false-alarms on correctly declined candidates") {
		t.Fatalf("finding unit %q", d.Units[2].Text)
	}
	for i, u := range d.Units {
		if !strings.Contains(d.Body, u.Text) {
			t.Fatalf("unit %d is not a slice of the body: %q", i, u.Text)
		}
	}
	// The block ends at the first line land did not write: the agent's rework
	// prose after it, and the READY TO LAND block before the landing, are the
	// bead's history, not this review's body.
	for _, gone := range []string{"Rework (agate, attempt 2)", "READY TO LAND", "findings: design settled"} {
		if strings.Contains(d.Body, gone) {
			t.Fatalf("%q leaked into the review body:\n%s", gone, d.Body)
		}
	}
	m := d.Metadata
	if m.Status != "request_changes" || m.Type != "major" || m.PatchID != "" {
		t.Fatalf("metadata %+v", m)
	}
	if !slices.Equal(m.Paths, []string{"internal/townhealth/townhealth.go", "internal/daemon/spec_dispatch.go"}) {
		t.Fatalf("paths %v", m.Paths)
	}
	if !slices.Equal(m.Beads, []string{"gt-xiw7o"}) {
		t.Fatalf("beads %v", m.Beads)
	}
	if strings.Join(m.Labels, ",") != "severity:major,severity:minor,severity:info,class:review" {
		t.Fatalf("labels %v", m.Labels)
	}
	if d.Provenance.MR != "gt-xiw7o" || d.Provenance.ReviewedSHA != "2d0d7daee2915d57c4439aaef3cf59d57cf11440" || d.Provenance.Commit != "" {
		t.Fatalf("provenance %+v", d.Provenance)
	}
	if d.SourceUpdatedAt == nil || !d.SourceUpdatedAt.Equal(want) || m.UpdatedAt != "2026-10-02T22:01:24Z" {
		t.Fatalf("updated %v %q", d.SourceUpdatedAt, m.UpdatedAt)
	}

	// The landing record is the same review pipeline's approve verdict, and is
	// the only place a new review's patch id is recorded.
	d, err = v.Fetch(ctx, r.root(), xiwLanding)
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != "om approve 0.77 — gastown gt-xiw7o (landed)" {
		t.Fatalf("title %q", d.Title)
	}
	if d.Metadata.Status != "approve" || d.Metadata.PatchID != "40283a01a190df42548a0641770affa4b872abb6" || d.Metadata.Type != "" {
		t.Fatalf("metadata %+v", d.Metadata)
	}
	if !slices.Equal(d.Metadata.Beads, []string{"gt-xiw7o"}) {
		t.Fatalf("beads %v", d.Metadata.Beads)
	}
	if d.Provenance.MR != "" || d.Provenance.ReviewedSHA != "8e24639e2f2ab0c9c64377c80a9a3eecd2aa3fe4" || d.Provenance.Commit != "b6950eaa3e07357eb98a180d0111248c3ab7a841" {
		t.Fatalf("provenance %+v", d.Provenance)
	}
	for _, want := range []string{"patch_id: 40283a01a190df42548a0641770affa4b872abb6", "landed_at: 2026-10-02T22:01:23Z", "route: daemon"} {
		if !strings.Contains(d.Body, want) {
			t.Fatalf("body lacks %q:\n%s", want, d.Body)
		}
	}
}

// A rejection with no findings is still a verdict: its reason — the failing
// test, the gate output — is the whole review. The gate tail is bounded and
// indented by land, and the READY TO LAND block that follows it ends the
// block.
func TestBeadNoteGateRejectionCarriesItsTail(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	r.publish()
	const rejected = "gt-lkw88:684c36c6306401d06bd72343fcb6737a2ae30830"
	const landed = "landed:ffa6a66be04c20470ac7ca08754febd2b70e7ed8"
	v := &Verdicts{BD: fakeBD(t, beadNotes(t, "gt-lkw88", "2026-10-01T20:29:02Z"))}
	got := ids(t, v, r.root())
	if len(got) != 2 {
		t.Fatalf("listing %v; want the gate rejection and the landing", got)
	}
	d, err := v.Fetch(context.Background(), r.root(), rejected)
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != "om request_changes: gate failed on the merged tree: fail (gate exit 2 22s) — gastown gt-lkw88 (attempt 1)" {
		t.Fatalf("title %q", d.Title)
	}
	if d.Metadata.Status != "request_changes" || d.Metadata.Type != "" || len(d.Metadata.Paths) != 0 {
		t.Fatalf("metadata %+v", d.Metadata)
	}
	for _, want := range []string{"  | make: *** [lint] Error 1", "1 issues:"} {
		if !strings.Contains(d.Body, want) {
			t.Fatalf("body lacks the gate output %q:\n%s", want, d.Body)
		}
	}
	if strings.Contains(d.Body, "Worker: crew/operator") {
		t.Fatalf("the READY TO LAND block leaked into the rejection:\n%s", d.Body)
	}
	if _, err := v.Fetch(context.Background(), r.root(), landed); err != nil {
		t.Fatal(err)
	}
}

// The older rejections carry no Head and an MR bd renders as a deleted
// reference. The MR is recovered — it is what a later review pins by — and
// the identity falls back to the bead and the attempt, which is stable
// because land only appends blocks.
func TestBeadNoteOldRejectionWithoutHead(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	r.publish()
	v := &Verdicts{BD: fakeBD(t, beadNotes(t, "hm-8ib", "2026-09-11T06:13:15Z"))}
	ctx := context.Background()
	got := ids(t, v, r.root())
	if len(got) != 1 {
		t.Fatalf("listing %v; want hm-8ib:reject1", got)
	}
	d, err := v.Fetch(ctx, r.root(), "hm-8ib:reject1")
	if err != nil {
		t.Fatal(err)
	}
	if d.Provenance.MR != "hm-wisp-p0g" || d.Provenance.ReviewedSHA != "" {
		t.Fatalf("provenance %+v; want the MR recovered from [deleted:…]", d.Provenance)
	}
	if !strings.HasPrefix(d.Title, "om request_changes: findings on MR bead [deleted:hm-wisp-p0g]") ||
		!strings.HasSuffix(d.Title, "— gastown hm-8ib (attempt 1)") || !strings.Contains(d.Title, "…") {
		t.Fatalf("title %q; want the reason, capped, with the bead and attempt", d.Title)
	}
	if d.Metadata.Status != "request_changes" {
		t.Fatalf("metadata %+v", d.Metadata)
	}
}

// Land rejects on a failing test as readily as on om, and says so when om
// approved the head anyway: the rejection's status is the om verdict it names.
func TestBeadNoteRejectionStatusIsTheOmVerdictItNames(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	r.publish()
	v := &Verdicts{BD: fakeBD(t, beadNotes(t, "be-aru", "2026-09-10T18:45:09Z"))}
	d, err := v.Fetch(context.Background(), r.root(), "be-aru:reject1")
	if err != nil {
		t.Fatal(err)
	}
	if d.Metadata.Status != "approve" || d.Provenance.MR != "be-wisp-u88" {
		t.Fatalf("%+v %+v", d.Metadata, d.Provenance)
	}
	if !strings.HasPrefix(d.Title, "om approve: internal/storage/dolt/cli_dir_verify_test.go:59") {
		t.Fatalf("title %q", d.Title)
	}
}

// Two writers' landing records are in the corpus. land's opens with
// landed_commit and carries full shas; the overseer's manual landings, from
// before the landing worker existed, open with bead and rig and carry short
// ones. Both are read, and an om that never ran is filed as the token its
// message opens with, with the message left in the body.
func TestBeadNoteLandingRecordsFromBothWriters(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	r.publish()
	v := &Verdicts{BD: fakeBD(t,
		beadNotes(t, "gt-40ahk", "2026-09-30T13:41:48Z"),
		beadNotes(t, "gt-b5ugw", "2026-10-01T20:57:55Z"),
	)}
	ctx := context.Background()
	got := ids(t, v, r.root())
	if len(got) != 2 {
		t.Fatalf("listing %v; want both landings", got)
	}
	d, err := v.Fetch(ctx, r.root(), "landed:6c789621")
	if err != nil {
		t.Fatal(err)
	}
	if d.Metadata.Status != "skipped" || d.Metadata.PatchID != "a40a1e1d2b67" {
		t.Fatalf("metadata %+v; want the manual landing's own fields", d.Metadata)
	}
	if d.Provenance.ReviewedSHA != "6c789621" || d.Provenance.Commit != "8c4e2bd4" {
		t.Fatalf("provenance %+v", d.Provenance)
	}
	if !strings.Contains(d.Body, "route: overseer-manual (landing worker gt-v4ssj.2 not built)") {
		t.Fatalf("body:\n%s", d.Body)
	}

	d, err = v.Fetch(ctx, r.root(), "landed:d6f72db8fc8d7903d9d3d4e1470d0769638b02c3")
	if err != nil {
		t.Fatal(err)
	}
	if d.Metadata.Status != "error" {
		t.Fatalf("status %q; want one token, not the whole message", d.Metadata.Status)
	}
	if !strings.Contains(d.Body, "om_verdict: error:attempt 1: om review did not run: context deadline exceeded") {
		t.Fatalf("the om message must survive in the body:\n%s", d.Body)
	}
}

func TestVerdictToken(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"approve", "approve"},
		{"skipped", "skipped"},
		{"approve/0.60", "approve"},
		{"error:attempt 1: om review did not run: context deadline exceeded", "error"},
		{"overseer:4657c662", "overseer"},
	} {
		if got := verdictToken(tc.in); got != tc.want {
			t.Fatalf("verdictToken(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRejectionStatusWords(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{
		{"om requested changes (score 0.50, 5 finding(s))", "request_changes"},
		{"findings on MR bead [deleted:hm-wisp-p0g] (score 0.58 < 0.60; 2 major: …)", "request_changes"},
		{"om-editorial APPROVED this head (0.72) with a major finding", "approve"},
		{"om-editorial approve 0.9; the gate failed on the merged tree", "approve"},
		{"4 unchecked acceptance criteria", "request_changes"},
	} {
		if got := rejectionStatus(tc.reason); got != tc.want {
			t.Fatalf("rejectionStatus(%q) = %q, want %q", tc.reason, got, tc.want)
		}
	}
}

// A review the refinery wrote as a git note and land also recorded on the bead
// is one document, and the git note is the one that wins: it carries the
// findings' ids, the prior-findings ledger and the patch id the bead block
// does not.
func TestGitNoteWinsOverABeadBlockForTheSameReview(t *testing.T) {
	r := newRepo(t)
	c := r.commit("c")
	r.publish()
	r.note(c, fixture(t, "single.json"))
	block := "MERGE REJECTION (attempt 1): review - om requested changes\n" +
		"Branch: b\nTarget: main\nMR: gt-wisp-md9g\nHead: 4f1385fcbe23744520254103d23a39489b019a8e\n" +
		"- id:fromthebead sev:minor a.go:1 — a finding only the bead block has\n"
	var log bytes.Buffer
	v := &Verdicts{BD: fakeBD(t, beadRow{ID: "gt-wisp-md9g", UpdatedAt: "2026-10-02T00:00:00Z", Notes: block}), Log: &log}
	got := ids(t, v, r.root())
	if len(got) != 1 {
		t.Fatalf("listing %v; want the git-note verdict alone", got)
	}
	d, err := v.Fetch(context.Background(), r.root(), singleID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Title, "om approve 0.82") || strings.Contains(d.Body, "only the bead block has") {
		t.Fatalf("the bead block won:\n%s", d.Body)
	}
	if !strings.Contains(log.String(), "the git note holds review "+singleID) {
		t.Fatalf("the skip is not reported: %q", log.String())
	}
}

// A rejection land wrote before it recorded a Head names nothing to collide
// with, so its identity falls back to the work bead and the same review is two
// documents unless the two records are matched by what they reviewed. The
// findings carry the ids om hashed their content into, and the git note wins
// as it does for a block that does name a Head.
func TestGitNoteWinsOverAHeadlessBlockForTheSameReview(t *testing.T) {
	r := newRepo(t)
	c := r.commit("c")
	r.publish()
	r.note(c, fixture(t, "single.json"))
	block := "MERGE REJECTION (attempt 1): editorial - om gate approve, score 0.82, 1 finding(s)\n" +
		"Branch: polecat/marble/gt-md9g+mudmy72s\nTarget: main\nMR: [deleted:gt-wisp-md9g]\n" +
		"- id:44ab78298774 sev:minor docs/writing-for-agents.md:92 — R14 placed after the meta-rule it should precede\n"
	var log bytes.Buffer
	v := &Verdicts{BD: fakeBD(t, beadRow{ID: "gt-md9g", UpdatedAt: "2026-09-25T23:14:15Z", Notes: block}), Log: &log}
	got := ids(t, v, r.root())
	if len(got) != 1 {
		t.Fatalf("listing %v; want the git-note verdict alone", got)
	}
	if _, ok := got[singleID]; !ok {
		t.Fatalf("listing %v lacks %s", got, singleID)
	}
	if !strings.Contains(log.String(), "the git note holds review "+singleID) {
		t.Fatalf("the skip is not reported: %q", log.String())
	}
}

// The MR is not the review: an MR reviewed again answers different findings,
// and that block is a second document, not a copy of the first.
func TestHeadlessBlockWithOtherFindingsIsItsOwnReview(t *testing.T) {
	r := newRepo(t)
	c := r.commit("c")
	r.publish()
	r.note(c, fixture(t, "single.json"))
	block := "MERGE REJECTION (attempt 2): review - om requested changes\n" +
		"Branch: polecat/marble/gt-md9g+mudmy72s\nTarget: main\nMR: [deleted:gt-wisp-md9g]\n" +
		"- id:9e1c40b7f2a8 sev:major docs/writing-for-agents.md:92 — the same finding, re-hashed after an edit\n"
	v := &Verdicts{BD: fakeBD(t, beadRow{ID: "gt-md9g", UpdatedAt: "2026-09-26T00:00:00Z", Notes: block})}
	got := ids(t, v, r.root())
	if len(got) != 2 {
		t.Fatalf("listing %v; want the git note and the second review", got)
	}
	if _, ok := got["gt-md9g:reject2"]; !ok {
		t.Fatalf("listing %v lacks gt-md9g:reject2", got)
	}
}

// A review has one head: a landing record of a head the refurbished note
// already reviewed is the same review, whatever the two called it — here the
// note names the work bead where the note's MR field would sit, so the ids
// never meet.
func TestGitNoteWinsOverALandingRecordOfTheSameHead(t *testing.T) {
	r := newRepo(t)
	c := r.commit("c")
	r.publish()
	r.note(c, edit(t, fixture(t, "single.json"), map[string]any{"mr": "gt-md9g"}))
	block := "LANDING RECORD\nlanded_commit: " + c + "\ntarget: main\n" +
		"head: 4f1385fcbe23744520254103d23a39489b019a8e\nom_verdict: approve\nlanded_at: 2026-09-25T23:14:15Z\n"
	v := &Verdicts{BD: fakeBD(t, beadRow{ID: "gt-md9g", UpdatedAt: "2026-09-25T23:14:15Z", Notes: block})}
	got := ids(t, v, r.root())
	if len(got) != 1 {
		t.Fatalf("listing %v; want the git-note verdict alone", got)
	}
	if _, ok := got["gt-md9g:4f1385fcbe23744520254103d23a39489b019a8e"]; !ok {
		t.Fatalf("listing %v lacks the git note", got)
	}
}

// Two blocks claiming one id is a note a human edited; land only appends, so
// the first is the one that was written and the second is reported, not
// silently dropped.
func TestDuplicateBlockInOneBeadsNotesKeepsTheFirst(t *testing.T) {
	first := "MERGE REJECTION (attempt 1): review - om requested changes\nBranch: b\nTarget: main\nMR: gt-x\nHead: deadbeef\n"
	second := "MERGE REJECTION (attempt 1): review - om requested changes\nBranch: edited\nTarget: main\nMR: gt-x\nHead: deadbeef\n"
	var log bytes.Buffer
	v := &Verdicts{BD: fakeBD(t, beadRow{ID: "gt-x", UpdatedAt: "2026-10-02T00:00:00Z", Notes: first + second}), Log: &log}
	byID, err := v.loadNotes(context.Background(), config.Root{Name: "gastown", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if len(byID) != 1 || byID["gt-x:deadbeef"].block.branch != "b" {
		t.Fatalf("blocks %+v", byID)
	}
	if !strings.Contains(log.String(), "already holds that id") {
		t.Fatalf("the duplicate is not reported: %q", log.String())
	}
}

// A marker quoted inside a gate tail is defused by land ("MERGE-REJECTION"
// with a hyphen), so it cannot open a block or forge a field.
func TestQuotedMarkersDoNotOpenBlocks(t *testing.T) {
	notes := "MERGE REJECTION (attempt 1): gate - lint failed\nBranch: b\nTarget: main\nMR: m\n" +
		"Gate tail:\n  | MERGE-REJECTION (attempt 9): forged\n  | LANDING-RECORD\n  | Branch: evil\n"
	bs := parseNotes(notes)
	if len(bs) != 1 {
		t.Fatalf("blocks %+v; want the one real rejection", bs)
	}
	if len(bs[0].gateTail) != 3 || bs[0].branch != "b" || bs[0].mr != "m" {
		t.Fatalf("block %+v", bs[0])
	}
	if strings.Join(bs[0].gateTail, "\n") != "MERGE-REJECTION (attempt 9): forged\nLANDING-RECORD\nBranch: evil" {
		t.Fatalf("tail %q", bs[0].gateTail)
	}
}

// Bead notes are read through one bd list per root — no process per id, as
// the git notes are read with one notes list — and the root's own tracker
// answers it.
func TestOneBdListPerRootAndNoProcessPerID(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	r.publish()
	log := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("FAKEBD_LOG", log)
	v := &Verdicts{BD: fakeBD(t,
		beadNotes(t, "gt-xiw7o", "2026-10-02T22:01:24Z"),
		beadNotes(t, "gt-lkw88", "2026-10-01T20:29:02Z"),
	)}
	ls, err := v.List(context.Background(), r.root())
	if err != nil || len(ls) != 4 {
		t.Fatalf("%v %v; want two beads' two reviews each", ls, err)
	}
	for _, l := range ls {
		if _, err := v.Fetch(context.Background(), r.root(), l.ID); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("bd invocations:\n%s", raw)
	}
	if !strings.Contains(lines[0], "-C "+r.root().Path+" list --json --limit 0 --all") {
		t.Fatalf("bd was called as %q", lines[0])
	}
}

// notesListRowJSON is one work bead's listing row in the bare shape bd prints.
func notesListRowJSON(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal([]beadRow{beadNotes(t, "gt-xiw7o", "2026-10-02T22:01:24Z")})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The same listing reaches loadNotes in either shape bd prints: bare, or
// wrapped in the schema_version envelope the bd of be-bxjn emits. Both yield
// the bead's note verdicts, so the newer bd loses no review.
func TestLoadNotesReadsBareAndEnvelopedListAlike(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	r.publish()
	want := map[string]time.Time{
		xiwRejection: time.Date(2026, 10, 2, 22, 1, 24, 0, time.UTC),
		xiwLanding:   time.Date(2026, 10, 2, 22, 1, 24, 0, time.UTC),
	}
	row := notesListRowJSON(t)
	for _, tc := range []struct{ name, body string }{
		{"bare", row},
		{"enveloped", `{"schema_version":1,"data":` + row + `}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ids(t, &Verdicts{BD: fakeBDBody(t, tc.body)}, r.root())
			if len(got) != len(want) {
				t.Fatalf("listing %v; want the bead's %d note verdicts", got, len(want))
			}
			for id, wantUpdated := range want {
				updated, ok := got[id]
				if !ok || !updated.Equal(wantUpdated) {
					t.Fatalf("listing %v; %s wants %v", got, id, wantUpdated)
				}
			}
		})
	}
}

// A listing that carries a pagination block is a page, not the whole answer,
// and is refused the way the beads source refuses it: sync tombstones every
// stored id a listing omits, so reading the page as the whole would delete the
// reviews it left out.
func TestPagedNotesListingFailsClosed(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	body := `{"schema_version":1,"data":` + notesListRowJSON(t) +
		`,"pagination":{"total":1,"limit":1,"offset":0,"has_more":true}}`
	_, err := (&Verdicts{BD: fakeBDBody(t, body)}).List(context.Background(), r.root())
	if err == nil {
		t.Fatal("a paged listing must fail the rig, not read as the whole")
	}
	if !strings.Contains(err.Error(), "bd list json") {
		t.Fatalf("error %v must name the decode", err)
	}
}

// With no bd named the source reads the git notes and nothing else — the
// contract Verdicts.BD documents, and the one the git-note tests predating
// bead notes rely on. With a bd, the same empty repo answers the same notes
// plus the bead's reviews.
func TestNoBdReadsGitNotesOnly(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	if got := ids(t, &Verdicts{}, r.root()); len(got) != 0 {
		t.Fatalf("listing %v; want the empty git-note listing", got)
	}
	withBd := &Verdicts{BD: fakeBD(t, beadNotes(t, "gt-xiw7o", "2026-10-02T22:01:24Z"))}
	if got := ids(t, withBd, r.root()); len(got) != 2 {
		t.Fatalf("listing %v; want the bead's two reviews", got)
	}
}

// A bd that cannot answer fails the rig. Sync tombstones the ids a listing
// omits, so answering with the git notes alone while bd is down would delete
// every review the source could not read.
func TestBdFailureFailsTheListing(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	t.Setenv("FAKEBD_DIR", filepath.Join(t.TempDir(), "gone"))
	v := &Verdicts{BD: fakeBDBin(t)}
	if _, err := v.List(context.Background(), r.root()); err == nil {
		t.Fatal("a bd that cannot answer must fail the rig")
	}
}

// The verdicts source runs bd where the rig's store is, the rule the beads
// source applies: a root-style rig (<rig>/.beads with metadata.json, no
// redirect) is run from the rig root. Both error texts name that directory.
func TestVerdictsBDUsesRigRootForARootStyleRig(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	r.publish()
	rigRoot := filepath.Join(t.TempDir(), "gastown")
	if err := os.MkdirAll(filepath.Join(rigRoot, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rigRoot, ".beads", "metadata.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := r.root()
	root.Path = filepath.Join(rigRoot, "mayor", "rig")
	log := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("FAKEBD_LOG", log)
	v := &Verdicts{BD: fakeBD(t, beadNotes(t, "gt-xiw7o", "2026-10-02T22:01:24Z"))}
	if got := ids(t, v, root); len(got) != 2 {
		t.Fatalf("listing %v; want the bead's two reviews", got)
	}
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(argv), "-C "+rigRoot+" list ") {
		t.Fatalf("bd was called as %q; want -C %s", argv, rigRoot)
	}
	t.Setenv("FAKEBD_DIR", t.TempDir())
	if _, err := (&Verdicts{BD: fakeBDBin(t)}).List(context.Background(), root); err == nil || !strings.Contains(err.Error(), "bd [list") || !strings.Contains(err.Error(), "in "+rigRoot) {
		t.Fatalf("a failing bd must name %s: %v", rigRoot, err)
	}
	if _, err := (&Verdicts{BD: fakeBDBody(t, "[{")}).List(context.Background(), root); err == nil || !strings.Contains(err.Error(), "bd list json in "+rigRoot) {
		t.Fatalf("an unreadable listing must name %s: %v", rigRoot, err)
	}
}

// A root whose beads carry no notes is explained with the number bd listed and
// zero with notes, never note text.
func TestVerdictsExplainCountsBeadsWithoutNotes(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	v := &Verdicts{BD: fakeBD(t,
		beadRow{ID: "gt-a", UpdatedAt: "2026-10-02T00:00:00Z"},
		beadRow{ID: "gt-b", UpdatedAt: "2026-10-02T00:00:00Z"},
	)}
	if got := (&Verdicts{}).Explain(r.root()); got != "" {
		t.Fatalf("Explain before a listing = %q, want empty", got)
	}
	ids(t, v, r.root())
	want := "2 beads listed, 0 with notes, 0 with review blocks, 0 git-note verdicts"
	if got := v.Explain(r.root()); got != want {
		t.Fatalf("Explain = %q, want %q", got, want)
	}
	r.note(r.commit("d"), fixture(t, "single.json"))
	v.BD = fakeBD(t, beadRow{ID: "gt-plain", Notes: "rework notes, no block"}, beadNotes(t, "gt-xiw7o", "2026-10-02T22:01:24Z"))
	ids(t, v, r.root())
	if got := v.Explain(r.root()); got != "2 beads listed, 2 with notes, 1 with review blocks, 1 git-note verdicts" {
		t.Fatalf("Explain = %q", got)
	}
}

func bdCalls(t *testing.T, log string) []string {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// A listing the beads source read serves the verdicts source too: one bd list,
// the same note verdicts, and Take forgets what it hands over.
func TestSharedListingIsReadOnce(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	log := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("FAKEBD_LOG", log)
	shared := &beads.Listings{}
	bin := fakeBD(t, beadNotes(t, "gt-xiw7o", "2026-10-02T22:01:24Z"))
	if _, err := (beads.Beads{BD: bin, Listings: shared}).List(context.Background(), r.root()); err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 10, 2, 22, 1, 24, 0, time.UTC)
	got := ids(t, &Verdicts{BD: bin, Listings: shared}, r.root())
	if len(got) != 2 || !got[xiwRejection].Equal(want) || !got[xiwLanding].Equal(want) {
		t.Fatalf("listing %v; want the bead's two note verdicts", got)
	}
	if _, ok := shared.Take(r.root().BeadsWorkDir()); ok {
		t.Fatal("Take must forget the rows it returns")
	}
	if calls := bdCalls(t, log); len(calls) != 1 || !strings.Contains(calls[0], "list --json --limit 0 --all") {
		t.Fatalf("bd calls %q; want one --all list", calls)
	}
}

// With nothing shared, or after the beads listing failed, the verdicts source
// reads the rows itself with the beads source's call, --all and no --status,
// and a bd that fails is its own error.
func TestVerdictsAloneListsWithAll(t *testing.T) {
	row := beadNotes(t, "gt-xiw7o", "2026-10-02T22:01:24Z")
	for _, tc := range []struct {
		name      string
		share     bool
		wantCalls int
	}{
		{"nothing shared", false, 1},
		{"after a failed beads listing", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRepo(t)
			r.commit("c")
			log := filepath.Join(t.TempDir(), "argv.log")
			t.Setenv("FAKEBD_LOG", log)
			shared := &beads.Listings{}
			if tc.share {
				t.Setenv("FAKEBD_DIR", filepath.Join(t.TempDir(), "gone"))
				if _, err := (beads.Beads{BD: fakeBDBin(t), Listings: shared}).List(context.Background(), r.root()); err == nil {
					t.Fatal("the beads listing must fail")
				}
			}
			v := &Verdicts{BD: fakeBD(t, row)}
			if tc.share {
				v.Listings = shared
			}
			if got := ids(t, v, r.root()); len(got) != 2 {
				t.Fatalf("listing %v; want the bead's two note verdicts", got)
			}
			calls := bdCalls(t, log)
			last := calls[len(calls)-1]
			if len(calls) != tc.wantCalls || !strings.Contains(last, "list --json --limit 0 --all") || strings.Contains(last, "--status") {
				t.Fatalf("bd calls %q; want %d, last --all and no --status", calls, tc.wantCalls)
			}
			if tc.share {
				// The rows are spent: the next listing is the verdicts
				// source's own, and its failure is its own error.
				v.BD = fakeBDBin(t)
				t.Setenv("FAKEBD_DIR", filepath.Join(t.TempDir(), "gone"))
				if _, err := v.List(context.Background(), r.root()); err == nil || !strings.Contains(err.Error(), "bd [list --json --limit 0 --all]") {
					t.Fatalf("err = %v; want its own bd list error", err)
				}
			}
		})
	}
}
