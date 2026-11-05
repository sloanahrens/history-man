package commits

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/source"
)

// repo is a fixture repository with a deterministic identity and clock.
type repo struct {
	t    *testing.T
	dir  string
	tick int
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "Fixture")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "fixture@example.com")
	}
	r := &repo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	return r
}

// gitIn runs git in dir; the fixture helpers use it to build the clone and
// the bare repo from the same source repo.
func (r *repo) gitIn(dir string, args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	date := fmt.Sprintf("2026-09-%02dT10:00:00Z", 1+r.tick)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *repo) git(args ...string) string { return r.gitIn(r.dir, args...) }

// commit writes each path (content = its name plus the message) and
// commits them with msg; it returns the new sha.
func (r *repo) commit(msg string, paths ...string) string {
	r.t.Helper()
	r.tick++
	for _, p := range paths {
		full := filepath.Join(r.dir, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(p+"\n"+msg+"\n"), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

func (r *repo) root() config.Root { return config.Root{Name: "hm", Path: r.dir, IsRig: true} }

// clone makes a mayor/rig-style clone of r: a work tree checked out at r's
// tip, with refs/remotes/origin/main at fetched — where the last fetch the
// town ran for it left off.
func (r *repo) clone(fetched string) string {
	r.t.Helper()
	dir := filepath.Join(r.t.TempDir(), "mayor-rig")
	r.gitIn(filepath.Dir(dir), "clone", "-q", r.dir, "mayor-rig")
	r.gitIn(dir, "update-ref", "refs/remotes/origin/main", fetched)
	return dir
}

// bareRig makes what a rig's shared .repo.git holds: refs/remotes/origin/main
// at ref and, as in the town, no refs/remotes/origin/HEAD.
func (r *repo) bareRig(ref string) string {
	r.t.Helper()
	dir := filepath.Join(r.t.TempDir(), "rig.git")
	r.gitIn(filepath.Dir(dir), "init", "-q", "--bare", "rig.git")
	r.gitIn(r.dir, "push", "-q", dir, ref+":refs/remotes/origin/main")
	return dir
}

func src() *Commits { return &Commits{Prefixes: []string{"hm", "gt", "hq", "claude"}} }

func ids(t *testing.T, c *Commits, root config.Root) []string {
	t.Helper()
	ls, err := c.List(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range ls {
		out = append(out, l.ID)
	}
	return out
}

func TestNoiseProducesNoDocuments(t *testing.T) {
	r := newRepo(t)
	keep := r.commit("add the reader (hm-1g5.2)", "a.go")
	r.commit("WIP: checkpoint", "b.go")
	r.commit("wip more", "b.go")
	r.commit("fixup! add the reader", "a.go")
	r.commit("squash! add the reader", "a.go")
	r.commit("land: crew/operator", "c.go")
	r.commit("Merge pull request #3 from x/y", "d.go")
	r.commit("bd: backup", ".beads/issues.jsonl", ".beads/sub/x.json")
	r.git("checkout", "-q", "-b", "side")
	side := r.commit("side work", "side.go")
	r.git("checkout", "-q", "main")
	keep2 := r.commit("main work", "main.go")
	r.tick++
	r.git("merge", "-q", "--no-ff", "-m", "join side", "side")

	got := ids(t, src(), r.root())
	want := map[string]bool{keep: true, side: true, keep2: true}
	if len(got) != len(want) {
		t.Fatalf("listed %d commits %v; want %d (%v)", len(got), got, len(want), want)
	}
	for _, id := range got {
		if !want[id] {
			t.Fatalf("listed unexpected %s", id)
		}
	}
}

func TestWIPRegexIsAWordNotAPrefix(t *testing.T) {
	r := newRepo(t)
	sha := r.commit("wipe stale caches", "a.go")
	if got := ids(t, src(), r.root()); len(got) != 1 || got[0] != sha {
		t.Fatalf("%v", got)
	}
}

func TestFetchRendersCommit(t *testing.T) {
	r := newRepo(t)
	r.commit("init", "README.md")
	sha := r.commit("source: read-only commit source (hm-1g5.2)\n\nFollows gt-a6g and hq-wisp9; zz-foo is not a rig.\nThe read-only rule holds.",
		"internal/source/commits/commits.go", ".beads/issues.jsonl", "docs/x.md")
	c := src()
	root := r.root()
	ls, err := c.List(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	var updated time.Time
	for _, l := range ls {
		if l.ID == sha {
			updated = l.UpdatedAt
		}
	}
	wantTime := time.Date(2026, 9, 3, 10, 0, 0, 0, time.UTC)
	if !updated.Equal(wantTime) {
		t.Fatalf("listing updated_at %v; want committer time %v", updated, wantTime)
	}
	d, err := c.Fetch(context.Background(), root, sha)
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != model.KindCommit || d.Rig != "hm" || d.SourceID != sha || d.Title != "source: read-only commit source (hm-1g5.2)" {
		t.Fatalf("%+v", d)
	}
	paths := []string{".beads/issues.jsonl", "docs/x.md", "internal/source/commits/commits.go"}
	if !reflect.DeepEqual(d.Metadata.Paths, paths) {
		t.Fatalf("paths %v", d.Metadata.Paths)
	}
	if want := []string{"hm-1g5.2", "gt-a6g", "hq-wisp9"}; !reflect.DeepEqual(d.Metadata.Beads, want) {
		t.Fatalf("beads %v; want %v", d.Metadata.Beads, want)
	}
	if d.Metadata.UpdatedAt != "2026-09-03T10:00:00Z" || d.SourceUpdatedAt == nil || !d.SourceUpdatedAt.Equal(wantTime) {
		t.Fatalf("updated %q %v", d.Metadata.UpdatedAt, d.SourceUpdatedAt)
	}
	if d.Provenance.Repo != "hm" || d.Provenance.SHA != sha || !reflect.DeepEqual(d.Provenance.Paths, paths) {
		t.Fatalf("provenance %+v", d.Provenance)
	}
	wantBody := "source: read-only commit source (hm-1g5.2)\n\nFollows gt-a6g and hq-wisp9; zz-foo is not a rig.\nThe read-only rule holds.\n\nfiles: .beads/issues.jsonl, docs/x.md, internal/source/commits/commits.go"
	if d.Body != wantBody {
		t.Fatalf("body:\n%q\nwant:\n%q", d.Body, wantBody)
	}
	if len(d.Units) != 1 || d.Units[0].Text != d.Body || d.ContentHash == "" {
		t.Fatalf("units %+v hash %q", d.Units, d.ContentHash)
	}
}

func TestPathCapsAndLongBodies(t *testing.T) {
	r := newRepo(t)
	var many []string
	for i := 0; i < 210; i++ {
		many = append(many, fmt.Sprintf("f/%03d.txt", i))
	}
	wide := r.commit("touch many files", many...)
	long := r.commit("long body\n\n"+strings.Repeat("x", 70*1024), "a.txt")
	c := src()
	root := r.root()
	ids(t, c, root)

	d, err := c.Fetch(context.Background(), root, wide)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Metadata.Paths) != 200 || len(d.Provenance.Paths) != 200 {
		t.Fatalf("paths %d / %d; want 200", len(d.Metadata.Paths), len(d.Provenance.Paths))
	}
	files := d.Body[strings.LastIndex(d.Body, "files: "):]
	if n := strings.Count(files, ".txt"); n != 50 || !strings.Contains(files, "(+160 more)") {
		t.Fatalf("files line lists %d paths: %q", n, files[len(files)-40:])
	}

	d, err = c.Fetch(context.Background(), root, long)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Body, truncMarker) || len(d.Body) > 8000+len("long body\n\n")+len(truncMarker)+len("\n\nfiles: a.txt")+8 {
		t.Fatalf("long body not truncated: %d bytes", len(d.Body))
	}
}

func TestRewrittenHistoryDropsOldSHA(t *testing.T) {
	r := newRepo(t)
	r.commit("base", "a.go")
	old := r.commit("to be rewritten", "b.go")
	c := src()
	if got := ids(t, c, r.root()); len(got) != 2 {
		t.Fatalf("%v", got)
	}
	r.git("reset", "-q", "--hard", "HEAD~1")
	repl := r.commit("rewritten", "b.go")
	got := ids(t, c, r.root())
	if len(got) != 2 {
		t.Fatalf("%v", got)
	}
	for _, id := range got {
		if id == old {
			t.Fatalf("old sha %s still listed after rewrite: %v", old, got)
		}
	}
	if _, err := c.Fetch(context.Background(), r.root(), old); err == nil {
		t.Fatal("fetch of a rewritten-away sha must fail")
	}
	if _, err := c.Fetch(context.Background(), r.root(), repl); err != nil {
		t.Fatal(err)
	}
}

func TestRefPrefersOriginHEADThenOriginMainThenHEAD(t *testing.T) {
	r := newRepo(t)
	a := r.commit("a", "a")
	b := r.commit("b", "b")
	c := r.commit("c", "c")
	root := r.root()
	if got := ids(t, src(), root); len(got) != 3 {
		t.Fatalf("HEAD: %v", got)
	}
	r.git("update-ref", "refs/remotes/origin/main", b)
	if got := ids(t, src(), root); len(got) != 2 || contains(got, c) {
		t.Fatalf("origin/main: %v", got)
	}
	r.git("update-ref", "refs/remotes/origin/trunk", a)
	r.git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
	if got := ids(t, src(), root); len(got) != 1 || got[0] != a {
		t.Fatalf("origin/HEAD: %v", got)
	}
}

// A rig's clone stops at the last fetch the town ran for it; the shared
// bare .repo.git is what the refinery keeps current. The listing must be
// the bare repo's, or hm indexes history days out of date.
func TestListReadsGitDirNotTheStaleClone(t *testing.T) {
	r := newRepo(t)
	base := r.commit("base", "a.go")
	newer := r.commit("newer fix (hm-cam)", "b.go")
	clone := r.clone(base) // the clone has not fetched since base
	bare := r.bareRig("main")

	// The fixture's clone really is behind, or the test proves nothing.
	stale := ids(t, src(), config.Root{Name: "hm", Path: clone, IsRig: true})
	if len(stale) != 1 || stale[0] != base {
		t.Fatalf("clone listing %v; want only %s", stale, base)
	}

	got := ids(t, src(), config.Root{Name: "hm", Path: clone, IsRig: true, GitDir: bare})
	if len(got) != 2 || !contains(got, newer) || !contains(got, base) {
		t.Fatalf("listing %v; want the bare repo's %s and %s", got, base, newer)
	}
}

// The town's bare repos carry no refs/remotes/origin/HEAD, so the listing
// comes from their refs/remotes/origin/main by the ref ladder.
func TestGitDirWithoutOriginHEADReadsOriginMain(t *testing.T) {
	r := newRepo(t)
	base := r.commit("base", "a.go")
	mid := r.commit("mid", "b.go")
	tip := r.commit("tip", "c.go")
	bare := r.bareRig(mid)

	if out, err := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/HEAD").Output(); err == nil {
		t.Fatalf("the fixture bare repo has refs/remotes/origin/HEAD at %q", strings.TrimSpace(string(out)))
	}

	got := ids(t, src(), config.Root{Name: "hm", Path: r.dir, IsRig: true, GitDir: bare})
	if len(got) != 2 || !contains(got, base) || !contains(got, mid) {
		t.Fatalf("listing %v; want the bare repo's origin/main history %s, %s", got, base, mid)
	}
	if contains(got, tip) {
		t.Fatalf("listing %v holds %s, which only the clone's HEAD has", got, tip)
	}
}

// A rig's bare .repo.git keeps its own HEAD at the main the town made it
// from, months old. A GitDir root must read only origin's refs, so a missing
// origin/main is the "no history" error rather than that stale HEAD; a clone
// at Path has no origin refs and still falls back to its checked-out HEAD.
func TestGitDirRefsExcludeStaleHead(t *testing.T) {
	r := newRepo(t)
	base := r.commit("base", "a.go")
	tip := r.commit("tip", "c.go")

	// bare makes a .repo.git whose own HEAD is at tip, as the town's carry
	// the local main, with origin/main at base when withOriginMain is set.
	bare := func(withOriginMain bool) string {
		dir := filepath.Join(t.TempDir(), "rig.git")
		r.gitIn(filepath.Dir(dir), "init", "-q", "--bare", "rig.git")
		r.gitIn(dir, "symbolic-ref", "HEAD", "refs/heads/main")
		r.gitIn(r.dir, "push", "-q", dir, tip+":refs/heads/main")
		if withOriginMain {
			r.gitIn(r.dir, "push", "-q", dir, base+":refs/remotes/origin/main")
		}
		return dir
	}
	withMain, noMain := bare(true), bare(false)
	for _, dir := range []string{withMain, noMain} {
		if got := r.gitIn(dir, "rev-parse", "--verify", "refs/heads/main^{commit}"); got != tip {
			t.Fatalf("fixture %s resolves HEAD's branch to %s; want %s", dir, got, tip)
		}
	}

	cases := []struct {
		name    string
		root    config.Root
		want    []string
		wantErr string
	}{
		{
			name: "GitDir reads origin/main over its stale HEAD",
			root: config.Root{Name: "hm", Path: r.dir, IsRig: true, GitDir: withMain},
			want: []string{base},
		},
		{
			name:    "GitDir with no origin/main errors despite a present HEAD",
			root:    config.Root{Name: "hm", Path: r.dir, IsRig: true, GitDir: noMain},
			wantErr: "no history to read (tried refs/remotes/origin/HEAD, refs/remotes/origin/main)",
		},
		{
			name: "Path root still falls back to HEAD",
			root: r.root(),
			want: []string{base, tip},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ls, err := src().List(context.Background(), tc.root)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("List error = %v; want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(ls) != len(tc.want) {
				t.Fatalf("listed %d commits; want %d", len(ls), len(tc.want))
			}
			for _, w := range tc.want {
				if !hasID(ls, w) {
					t.Fatalf("listing is missing %s", w)
				}
			}
		})
	}
}

func hasID(ls []source.Listing, id string) bool {
	for _, l := range ls {
		if l.ID == id {
			return true
		}
	}
	return false
}

// Two roots can name the same clone directory and still read different git
// data. The cache keys on what is read, so listing one does not leave the
// other's Fetch looking in the wrong history.
func TestCacheKeyFollowsReadLocation(t *testing.T) {
	r := newRepo(t)
	base := r.commit("base", "a.go")
	newer := r.commit("newer", "b.go")
	clone := r.clone(base)
	bare := r.bareRig("main")
	readBare := config.Root{Name: "hm", Path: clone, IsRig: true, GitDir: bare}
	readClone := config.Root{Name: "hm", Path: clone, IsRig: true}

	c := src()
	for _, root := range []config.Root{readBare, readClone} {
		if _, err := c.List(context.Background(), root); err != nil {
			t.Fatal(err)
		}
	}
	d, err := c.Fetch(context.Background(), readBare, newer)
	if err != nil {
		t.Fatalf("fetch of the bare repo's newest commit: %v", err)
	}
	if d.SourceID != newer {
		t.Fatalf("fetched %s; want %s", d.SourceID, newer)
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestNotAGitRepoIsAnError(t *testing.T) {
	newRepo(t) // isolate git config
	if _, err := src().List(context.Background(), config.Root{Name: "x", Path: t.TempDir()}); err == nil {
		t.Fatal("want an error listing a directory that is not a repository")
	}
}

// wrapGit returns a git wrapper that appends each argv to a log file.
func wrapGit(t *testing.T) (bin, log string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log = filepath.Join(dir, "argv.log")
	bin = filepath.Join(dir, "git")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func TestOneGitLogPerRootAcrossListAndFetches(t *testing.T) {
	r1, r2 := newRepo(t), newRepo(t)
	for i := 0; i < 5; i++ {
		r1.commit(fmt.Sprintf("one %d", i), fmt.Sprintf("f%d", i))
		r2.commit(fmt.Sprintf("two %d", i), fmt.Sprintf("f%d", i))
	}
	bin, log := wrapGit(t)
	c := &Commits{GIT: bin, Prefixes: []string{"hm"}}
	roots := []config.Root{{Name: "one", Path: r1.dir}, {Name: "two", Path: r2.dir}}
	for _, root := range roots {
		ls, err := c.List(context.Background(), root)
		if err != nil || len(ls) != 5 {
			t.Fatalf("%v %v", ls, err)
		}
		for _, l := range ls {
			if _, err := c.Fetch(context.Background(), root, l.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	b, _ := os.ReadFile(log)
	logs := 0
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.Contains(" "+line+" ", " log ") {
			logs++
			if !strings.Contains(line, "--no-merges") || !strings.Contains(line, "-z") || !strings.Contains(line, "--name-only") {
				t.Fatalf("git log argv %q", line)
			}
		}
		for _, bad := range []string{"fetch", "commit", "update-ref", "gc"} {
			if strings.Contains(" "+line+" ", " "+bad+" ") {
				t.Fatalf("hm must never write to the repo: %q", line)
			}
		}
	}
	if logs != len(roots) {
		t.Fatalf("%d git log runs for %d roots:\n%s", logs, len(roots), b)
	}
}

func TestSubcommandSkipsConfigOptions(t *testing.T) {
	if got := subcommand([]string{"-c", "log.showSignature=false", "log", "--no-merges", "abc123"}); got != "log" {
		t.Fatalf("%q", got)
	}
	if got := subcommand([]string{"rev-parse", "--verify"}); got != "rev-parse" {
		t.Fatalf("%q", got)
	}
}
