package verdicts

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
)

// repo is a scratch git repository whose notes the tests write with the
// same `git notes --ref=om add` that wrote the historical om notes.
type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
	r := &repo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		r.t.Fatalf("git %v: %v: %s", args, err, errb.String())
	}
	return strings.TrimSpace(out.String())
}

// commit adds a commit on main and returns its sha.
func (r *repo) commit(msg string) string {
	r.t.Helper()
	r.git("commit", "-q", "--allow-empty", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

// orphan makes a commit no ref reaches, like a discarded rehearsal head.
func (r *repo) orphan(msg string) string {
	r.t.Helper()
	return r.git("commit-tree", "-m", msg, r.git("mktree")) // empty tree; stdin is empty
}

// publish points origin/main and origin/HEAD at main, as a clone has them.
func (r *repo) publish() {
	r.t.Helper()
	r.git("update-ref", "refs/remotes/origin/main", "HEAD")
	r.git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
}

func (r *repo) note(sha, body string) {
	r.t.Helper()
	r.git("notes", "--ref=om", "add", "-f", "-m", body, sha)
}

func (r *repo) root() config.Root {
	return config.Root{Name: "gastown", Path: r.dir, IsRig: true, GitDir: filepath.Join(r.dir, ".git")}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// edit decodes a fixture, applies set, and re-encodes it.
func edit(t *testing.T, raw string, set map[string]any) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	for k, v := range set {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func ids(t *testing.T, v *Verdicts, root config.Root) map[string]time.Time {
	t.Helper()
	ls, err := v.List(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]time.Time{}
	for _, l := range ls {
		out[l.ID] = l.UpdatedAt
	}
	return out
}

const (
	singleID   = "gt-wisp-md9g:4f1385fcbe23744520254103d23a39489b019a8e"
	attemptsID = "gt-wisp-biny:35ae1ed83b5d5a6dfc65de27b7e25076c286c1ac"
)

func TestCopiesDedupeToOneDocumentAndZeroFindingVerdictsAreSkipped(t *testing.T) {
	r := newRepo(t)
	rehearsal := r.orphan("rehearsal merge")
	landed := r.commit("landed")
	other := r.commit("other")
	quiet := r.commit("quiet")
	r.publish()

	single := fixture(t, "single.json")
	r.note(rehearsal, single)
	// A re-keyed backfill copy of the same review, stamped later: the
	// first-hand verdict still wins.
	r.note(landed, edit(t, single, map[string]any{"backfill": true, "reviewed_at": "2026-09-26T09:00:00Z", "score": 0.11}))
	r.note(other, fixture(t, "attempts.json"))
	r.note(quiet, fixture(t, "no-findings.json"))

	v := &Verdicts{}
	got := ids(t, v, r.root())
	if len(got) != 2 {
		t.Fatalf("listing %v; want the single and attempts verdicts only", got)
	}
	if _, ok := got[singleID]; !ok {
		t.Fatalf("listing %v lacks %s", got, singleID)
	}
	if _, ok := got[attemptsID]; !ok {
		t.Fatalf("listing %v lacks %s", got, attemptsID)
	}
	d, err := v.Fetch(context.Background(), r.root(), singleID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Title, "om approve 0.82") || strings.Contains(d.Body, "0.11") {
		t.Fatalf("the backfill copy won over the first-hand verdict:\n%s\n%s", d.Title, d.Body)
	}
	// The first-hand note sits on an unreachable rehearsal head; the
	// provenance names the copy that landed.
	if d.Provenance.Commit != landed {
		t.Fatalf("commit %q; want the reachable copy %s", d.Provenance.Commit, landed)
	}
	if d.Provenance.ReviewedSHA != "4f1385fcbe23744520254103d23a39489b019a8e" || d.Provenance.MR != "gt-wisp-md9g" {
		t.Fatalf("provenance %+v", d.Provenance)
	}
}

func TestIdenticalCopiesKeepTheReachableCommit(t *testing.T) {
	r := newRepo(t)
	rehearsal := r.orphan("rehearsal")
	landed := r.commit("landed")
	r.publish()
	single := fixture(t, "single.json")
	r.note(rehearsal, single)
	r.note(landed, single)
	v := &Verdicts{}
	if got := ids(t, v, r.root()); len(got) != 1 {
		t.Fatalf("listing %v; want one document for two copies", got)
	}
	d, err := v.Fetch(context.Background(), r.root(), singleID)
	if err != nil || d.Provenance.Commit != landed {
		t.Fatalf("%v commit %q; want %s", err, d.Provenance.Commit, landed)
	}
}

func TestFindingUnitsAndRendering(t *testing.T) {
	r := newRepo(t)
	c := r.commit("c")
	r.publish()
	r.note(c, fixture(t, "attempts.json"))
	d, err := (&Verdicts{}).Fetch(context.Background(), r.root(), attemptsID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != model.KindVerdict || d.Rig != "gastown" || d.SourceID != attemptsID {
		t.Fatalf("%+v", d)
	}
	if d.Title != "om approve 0.68: Hand-rolled PATH search drops exec.ErrDot and runs programs from the cwd (+3 more) — gastown jade" {
		t.Fatalf("title %q", d.Title)
	}
	if len(d.Units) != 5 {
		t.Fatalf("units %d; want header + 4 findings", len(d.Units))
	}
	for _, want := range []string{"approve", "0.68", "jade", "35156a0..35ae1ed", "b1f1c4fa4438fd9eef2c18e1a95188d594e2f87a", "2026-09-23T03:19:35", "6 resolved"} {
		if !strings.Contains(d.Units[0].Text, want) {
			t.Fatalf("header %q lacks %q", d.Units[0].Text, want)
		}
	}
	if d.Units[0].Provenance.FindingID != "" {
		t.Fatalf("header unit carries a finding id: %+v", d.Units[0].Provenance)
	}
	if got := d.Units[1]; got.Provenance.FindingID != "610e02714037" ||
		strings.TrimSpace(got.Text) != "[major] internal/cmd/slot.go:577 — Hand-rolled PATH search drops exec.ErrDot and runs programs from the cwd" {
		t.Fatalf("first finding unit %+v", got)
	}
	for i, u := range d.Units {
		if !strings.Contains(d.Body, u.Text) {
			t.Fatalf("unit %d is not a slice of the body: %q", i, u.Text)
		}
	}
	m := d.Metadata
	if m.Status != "approve" || m.Type != "major" || m.PatchID != "b1f1c4fa4438fd9eef2c18e1a95188d594e2f87a" {
		t.Fatalf("metadata %+v", m)
	}
	if strings.Join(m.Labels, ",") != "severity:major,severity:minor,severity:info,worker:jade" {
		t.Fatalf("labels %v", m.Labels)
	}
	if strings.Join(m.Paths, ",") != "internal/cmd/slot.go" {
		t.Fatalf("paths %v", m.Paths)
	}
	want := time.Date(2026, 9, 23, 3, 19, 35, 195253000, time.UTC)
	if d.SourceUpdatedAt == nil || !d.SourceUpdatedAt.Equal(want) || m.UpdatedAt != "2026-09-23T03:19:35Z" {
		t.Fatalf("updated %v %q", d.SourceUpdatedAt, m.UpdatedAt)
	}
	if d.Provenance.Rig != "gastown" || d.Provenance.Commit != c || d.ContentHash == "" {
		t.Fatalf("provenance %+v hash %q", d.Provenance, d.ContentHash)
	}
}

func TestLegacyNoteWithDetailAndNoMR(t *testing.T) {
	r := newRepo(t)
	c := r.commit("c")
	r.publish()
	r.note(c, fixture(t, "legacy-empty-mr.json"))
	v := &Verdicts{}
	id := "landed:" + c
	if got := ids(t, v, r.root()); len(got) != 1 {
		t.Fatalf("listing %v; want %s", got, id)
	}
	d, err := v.Fetch(context.Background(), r.root(), id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != "om approve 0.6: goBuildWholeModule ignores its worktree parameter (+3 more) — gastown" {
		t.Fatalf("title %q", d.Title)
	}
	if !strings.Contains(d.Units[1].Text, "[major] internal/cmd/done_test_verify.go:245 — goBuildWholeModule ignores its worktree parameter — The function takes") {
		t.Fatalf("finding with detail %q", d.Units[1].Text)
	}
	if d.Provenance.ReviewedSHA != c || d.Provenance.Commit != c || d.Provenance.MR != "" {
		t.Fatalf("provenance %+v", d.Provenance)
	}
	if d.SourceUpdatedAt != nil {
		t.Fatalf("a note with no reviewed_at has no source time, got %v", d.SourceUpdatedAt)
	}
}

func TestBackfillNoteIsItsOwnVerdict(t *testing.T) {
	r := newRepo(t)
	c := r.commit("c")
	r.note(c, fixture(t, "backfill.json"))
	v := &Verdicts{}
	id := "gt-wisp-hb96:0082e48d385427453d7d8d989cf6e4643265a562"
	d, err := v.Fetch(context.Background(), r.root(), id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Metadata.Type != "minor" || len(d.Units) != 4 || !strings.Contains(d.Units[2].Text, "internal/refinery/editorial/rekey.go — Verdict literal") {
		t.Fatalf("%+v\n%s", d.Metadata, d.Body)
	}
	// No origin refs here: HEAD is the fallback reachability ref.
	if d.Provenance.Commit != c {
		t.Fatalf("commit %q; want %s via HEAD", d.Provenance.Commit, c)
	}
}

func TestRerollChangesUpdatedAt(t *testing.T) {
	r := newRepo(t)
	c := r.commit("c")
	r.publish()
	single := fixture(t, "single.json")
	r.note(c, single)
	before := ids(t, &Verdicts{}, r.root())[singleID]

	r.note(c, edit(t, single, map[string]any{"reviewed_at": "2026-09-27T12:00:00Z", "score": 0.91, "attempt": 2}))
	v := &Verdicts{} // a new run
	after := ids(t, v, r.root())[singleID]
	if !after.After(before) {
		t.Fatalf("updated_at %v -> %v; a re-roll must move the cursor", before, after)
	}
	d, err := v.Fetch(context.Background(), r.root(), singleID)
	if err != nil || !strings.Contains(d.Title, "0.91") {
		t.Fatalf("%v %q", err, d.Title)
	}
}

func TestUnparseableNotesAreSkippedAndLogged(t *testing.T) {
	r := newRepo(t)
	a, b, c := r.commit("a"), r.commit("b"), r.commit("c")
	r.note(a, "not json at all")
	r.note(b, `[1,2,3]`)
	r.note(c, fixture(t, "single.json"))
	var log bytes.Buffer
	got := ids(t, &Verdicts{Log: &log}, r.root())
	if len(got) != 1 {
		t.Fatalf("listing %v; want only the parseable note", got)
	}
	if !strings.Contains(log.String(), a) || !strings.Contains(log.String(), b) {
		t.Fatalf("log %q names neither bad note", log.String())
	}
}

func TestNoNotesRefIsAnEmptyListing(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	ls, err := (&Verdicts{}).List(context.Background(), r.root())
	if err != nil || len(ls) != 0 {
		t.Fatalf("%v %v; want empty, no error", ls, err)
	}
}

func TestMissingGitDirIsAnError(t *testing.T) {
	root := config.Root{Name: "x", Path: t.TempDir(), GitDir: filepath.Join(t.TempDir(), "nope.git")}
	if _, err := (&Verdicts{}).List(context.Background(), root); err == nil {
		t.Fatal("a missing git dir must fail the rig, not list nothing")
	}
}

func TestFetchUnknownIDIsAnError(t *testing.T) {
	r := newRepo(t)
	r.commit("c")
	if _, err := (&Verdicts{}).Fetch(context.Background(), r.root(), "gt-x:abc"); err == nil {
		t.Fatal("want an error for an id the notes do not hold")
	}
}

func TestOneListTwoCatFilesAtMostOneRevListPerRootPerRun(t *testing.T) {
	r := newRepo(t)
	rehearsal := r.orphan("rehearsal")
	a, b := r.commit("a"), r.commit("b")
	r.publish()
	single := fixture(t, "single.json")
	r.note(rehearsal, single)
	r.note(a, single)
	r.note(b, fixture(t, "attempts.json"))

	log := filepath.Join(t.TempDir(), "argv.log")
	wrapper := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexec git \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	v := &Verdicts{Git: wrapper, Prefixes: []string{"gt"}}
	ls, err := v.List(context.Background(), r.root())
	if err != nil || len(ls) != 2 {
		t.Fatalf("%v %v", ls, err)
	}
	for _, l := range ls {
		if _, err := v.Fetch(context.Background(), r.root(), l.ID); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	count := func(sub string) int {
		n := 0
		for _, l := range lines {
			if strings.Contains(l, sub) {
				n++
			}
		}
		return n
	}
	// cat-file twice: the note blobs, then the commits they name (for bead ids).
	if count("notes --ref=om list") != 1 || count("cat-file --batch") != 2 || count("rev-list") > 1 || len(lines) > 4 {
		t.Fatalf("git invocations:\n%s", raw)
	}
	for _, l := range lines {
		if !strings.Contains(l, "--git-dir "+r.root().GitDir) {
			t.Fatalf("%q does not read the root's git dir", l)
		}
		if strings.Contains(l, "quality-review-om") || strings.Contains(l, "fetch") {
			t.Fatalf("%q", l)
		}
	}
}

func TestCatFileTruncatedHeaderIsAnError(t *testing.T) {
	v := &Verdicts{Git: writeScript(t, "printf 'abc blob'")}
	if _, err := v.catFile(context.Background(), config.Root{GitDir: t.TempDir()}, []string{"abc"}); err == nil {
		t.Fatal("a stream ending mid-header must be an error")
	}
}

func writeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The title leads with the most severe finding (first of equals), so a
// verdict is findable by its subject, not only by its finding lines.
func TestTitleLeadsWithTheMostSevereFinding(t *testing.T) {
	for _, tc := range []struct {
		findings []finding
		want     string
	}{
		{[]finding{{Severity: "minor", Title: "small"}, {Severity: "critical", Title: "big"}, {Severity: "critical", Title: "also big"}},
			"om request_changes 0.4: big (+2 more) — gastown rust"},
		{[]finding{{Severity: "major", Title: "only one"}}, "om request_changes 0.4: only one — gastown rust"},
		{[]finding{{Severity: "", Title: ""}, {Severity: "info", Title: "named"}}, "om request_changes 0.4: named (+1 more) — gastown rust"},
		{[]finding{{Severity: "major"}}, "om request_changes 0.4 — gastown rust (1 finding)"},
		{[]finding{{Severity: "major"}, {Severity: "minor"}}, "om request_changes 0.4 — gastown rust (2 findings)"},
	} {
		n := note{Rig: "gastown", Worker: "rust", Verdict: "request_changes", Score: 0.4, Findings: tc.findings}
		if got := title(n); got != tc.want {
			t.Fatalf("got %q, want %q", got, tc.want)
		}
	}
}

// A verdict records the beads its landed commit's message names, so hm
// context's bead search finds the reviews of the bead a change implements.
// Only known prefixes count, and a message git no longer has is no error.
func TestVerdictBeadsComeFromItsCommits(t *testing.T) {
	r := newRepo(t)
	landed := r.commit("land: polecat/quartz/gt-1ps62+muny7oac onto main\n\nFixes gt-9xyz; read-only mode untouched.")
	r.publish()
	r.note(landed, fixture(t, "single.json"))
	v := &Verdicts{Prefixes: []string{"gt"}}
	if _, err := v.List(context.Background(), r.root()); err != nil {
		t.Fatal(err)
	}
	d, err := v.Fetch(context.Background(), r.root(), singleID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(d.Metadata.Beads, []string{"gt-1ps62", "gt-9xyz"}) {
		t.Fatalf("beads %v", d.Metadata.Beads)
	}
}

// Beads also come from the reviewed head alone (no landed commit); with no
// prefixes configured there is no second cat-file; a cat-file failure on
// the commit read fails the listing rather than storing verdicts without
// their beads.
func TestVerdictBeadsFromHeadAndFailure(t *testing.T) {
	r := newRepo(t)
	r.commit("base")
	head := r.orphan("polecat work (gt-7head)")
	r.publish()
	var n map[string]any
	if err := json.Unmarshal([]byte(fixture(t, "single.json")), &n); err != nil {
		t.Fatal(err)
	}
	n["head_sha"] = head
	b, _ := json.Marshal(n)
	r.note(head, string(b))
	v := &Verdicts{Prefixes: []string{"gt"}}
	ls, err := v.List(context.Background(), r.root())
	if err != nil || len(ls) != 1 {
		t.Fatalf("%v %v", ls, err)
	}
	d, err := v.Fetch(context.Background(), r.root(), ls[0].ID)
	if err != nil || !slices.Equal(d.Metadata.Beads, []string{"gt-7head"}) {
		t.Fatalf("beads %v %v", d.Metadata.Beads, err)
	}

	// Fail only the second cat-file (the commit read).
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "git")
	script := "#!/bin/sh\ncase \"$*\" in *cat-file*) n=$(cat " + dir + "/n 2>/dev/null || echo 0); n=$((n+1)); echo $n > " + dir + "/n; [ $n -ge 2 ] && exit 3;; esac\nexec git \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Verdicts{Git: wrapper, Prefixes: []string{"gt"}}).List(context.Background(), r.root()); err == nil {
		t.Fatal("a failed commit read must fail the listing")
	}
	os.Remove(filepath.Join(dir, "n"))
	if _, err := (&Verdicts{Git: wrapper}).List(context.Background(), r.root()); err != nil {
		t.Fatalf("no prefixes, no commit read: %v", err)
	}
}
