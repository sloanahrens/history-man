package docs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/source"
)

func fixture(t *testing.T) config.Root {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "docs", "specs"), 0o755)
	os.MkdirAll(filepath.Join(dir, "src"), 0o755)
	os.MkdirAll(filepath.Join(dir, "node_modules", "pkg"), 0o755)
	os.MkdirAll(filepath.Join(dir, ".worktrees", "b"), 0o755)
	os.WriteFile(filepath.Join(dir, "docs", "specs", "a.md"), []byte("# Spec A\n\nintro\n\n## Problem\n\nbad\n\n### Detail\n\nmore\n\n## Solution\n\ngood\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "docs", "readme.txt"), []byte("not markdown"), 0o644)
	os.WriteFile(filepath.Join(dir, "CONTEXT.md"), []byte("**Source** — a system\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "src", "x.md"), []byte("# outside globs"), 0o644)
	os.WriteFile(filepath.Join(dir, "node_modules", "pkg", "dep.md"), []byte("# vendored"), 0o644)
	os.WriteFile(filepath.Join(dir, ".worktrees", "b", "w.md"), []byte("# worktree copy"), 0o644)
	exec.Command("git", "-C", dir, "init", "-q").Run()
	exec.Command("git", "-C", dir, "-c", "user.email=t@t", "-c", "user.name=t", "add", ".").Run()
	exec.Command("git", "-C", dir, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-qm", "init").Run()
	// A .md inside .git must never be listed: git's own tree is not documentation.
	os.WriteFile(filepath.Join(dir, ".git", "trap.md"), []byte("# git internals"), 0o644)
	return config.Root{Name: "om", Path: dir}
}

func TestListMatchesGlobsOnly(t *testing.T) {
	d := Docs{Globs: []string{"docs/**/*.md", "CONTEXT.md"}}
	ls, err := d.List(context.Background(), fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, l := range ls {
		ids[l.ID] = true
	}
	if len(ls) != 2 || !ids["docs/specs/a.md"] || !ids["CONTEXT.md"] {
		t.Fatalf("%+v", ls)
	}
}

func TestListSkipsVendoredDirs(t *testing.T) {
	// A catch-all glob is the only way to observe the skip: with a narrow glob
	// these paths would be excluded by the glob itself, not by the walk.
	d := Docs{Globs: []string{"**/*.md"}}
	ls, err := d.List(context.Background(), fixture(t))
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, l := range ls {
		ids[l.ID] = true
	}
	for _, skip := range []string{".git/trap.md", "node_modules/pkg/dep.md", ".worktrees/b/w.md"} {
		if ids[skip] {
			t.Fatalf("listed %q: %+v", skip, ls)
		}
	}
	if !ids["docs/specs/a.md"] || !ids["src/x.md"] {
		t.Fatalf("missed a real doc: %+v", ls)
	}
}

func TestFetchOutsideGitRepoHasNoCommit(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "docs"), 0o755)
	os.WriteFile(filepath.Join(dir, "docs", "plain.md"), []byte("# Plain\n\nbody\n"), 0o644)
	d := Docs{Globs: []string{"docs/**/*.md"}}
	doc, err := d.Fetch(context.Background(), config.Root{Name: "loose", Path: dir}, "docs/plain.md")
	if err != nil {
		t.Fatal(err)
	}
	if doc.Provenance.Commit != "" || doc.Provenance.Path != "docs/plain.md" || doc.Provenance.Repo != "loose" {
		t.Fatalf("provenance %+v", doc.Provenance)
	}
}

func TestFetchSectionsAndProvenance(t *testing.T) {
	root := fixture(t)
	d := Docs{Globs: []string{"docs/**/*.md"}}
	doc, err := d.Fetch(context.Background(), root, "docs/specs/a.md")
	if err != nil {
		t.Fatal(err)
	}
	if doc.Title != "Spec A" || doc.Rig != "om" || doc.Provenance.Path != "docs/specs/a.md" || len(doc.Provenance.Commit) != 40 {
		t.Fatalf("%+v", doc)
	}
	heads := []string{}
	for _, u := range doc.Units {
		heads = append(heads, u.Provenance.Heading)
	}
	want := []string{"Spec A", "Problem", "Detail", "Solution"}
	for i := range want {
		if i >= len(heads) || heads[i] != want[i] {
			t.Fatalf("headings %v want %v", heads, want)
		}
	}
	if doc.Metadata.Paths[0] != "docs/specs/a.md" {
		t.Fatalf("metadata %+v", doc.Metadata)
	}
}

type infoFails struct {
	fs.DirEntry
	err error
}

func (infoFails) IsDir() bool                  { return false }
func (e infoFails) Info() (fs.FileInfo, error) { return nil, e.err }

func TestWalkFuncFailsUnreadablePathsBelowRoot(t *testing.T) {
	t.Parallel()
	root := config.Root{Path: t.TempDir()}
	file := filepath.Join(root.Path, "docs", "a.md")
	for _, r := range []struct {
		name, path string
		entry      fs.DirEntry
		err, want  error // want nil: the path is skipped
	}{
		{"permission", file, nil, &fs.PathError{Op: "open", Path: file, Err: fs.ErrPermission}, fs.ErrPermission},
		{"removed", file, nil, &fs.PathError{Op: "open", Path: file, Err: fs.ErrNotExist}, nil},
		{"info", file, infoFails{err: fs.ErrPermission}, nil, fs.ErrPermission},
	} {
		var out []source.Listing
		err := Docs{Globs: []string{"docs/**/*.md"}}.walkFunc(root, &out)(r.path, r.entry, r.err)
		if r.want == nil && err != nil || r.want != nil && (!errors.Is(err, r.want) || !strings.Contains(err.Error(), r.path)) {
			t.Fatalf("%s: got %v, want %v naming %s", r.name, err, r.want, r.path)
		}
	}
}
