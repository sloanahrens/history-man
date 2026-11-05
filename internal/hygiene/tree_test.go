package hygiene

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// TestNoOperatorNameInTree scans the files git would carry and fails on any
// line that carries a blocked word or matches a shape rule outside the
// allowlist, naming the file, the line and the rule.
func TestNoOperatorNameInTree(t *testing.T) {
	root := repoRoot(t)
	blocked := mustBlocked(t)
	paths, err := trackedFiles(root)
	if err != nil {
		t.Fatalf("list tracked files: %v", err)
	}
	if err := ValidateAllow(DefaultAllow(), paths); err != nil {
		t.Fatalf("allowlist: %v", err)
	}
	got, err := Scan(os.DirFS(root), paths, DefaultRules(), blocked, DefaultAllow())
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	for _, f := range got {
		t.Errorf("tracked file carries the operator's details: %s", f)
	}
}

// TestTreeScanWorksInLinkedWorktree runs git worktree add into a temp
// directory, scans that checkout as the root and expects the same findings as
// the main checkout. A linked worktree has a .git FILE, not a directory, so
// the scan may never assume one: it reads only the paths git lists, and .git
// is not one of them.
func TestTreeScanWorksInLinkedWorktree(t *testing.T) {
	root := repoRoot(t)
	blocked := mustBlocked(t)
	wt := filepath.Join(t.TempDir(), "wt")
	runGit(t, root, "worktree", "add", "--detach", wt, "HEAD")
	t.Cleanup(func() {
		cmd := exec.Command("git", "-C", root, "worktree", "remove", "--force", wt)
		if err := cmd.Run(); err != nil {
			t.Errorf("remove linked worktree: %v", err)
		}
	})

	info, err := os.Stat(filepath.Join(wt, ".git"))
	if err != nil {
		t.Fatalf("stat linked worktree: %v", err)
	}
	if info.IsDir() {
		t.Fatalf("%s/.git is a directory; this test needs a linked worktree", wt)
	}

	paths, err := trackedFiles(wt)
	if err != nil {
		t.Fatalf("list tracked files in the linked worktree: %v", err)
	}
	for _, p := range paths {
		if p == ".git" {
			t.Fatalf("the scanned paths include .git, which is a text file in a linked worktree")
		}
	}

	want := scanCheckout(t, root, blocked)
	got := scanPaths(t, wt, paths, blocked)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("findings in the linked worktree %v; want the main checkout's %v", got, want)
	}
}

// scanCheckout lists what git carries under root and scans it. blocked comes
// from the package's digest file rather than from the scanned tree, so the test
// can scan a checkout of an older commit.
func scanCheckout(t *testing.T, root string, blocked map[string]bool) []Finding {
	t.Helper()
	paths, err := trackedFiles(root)
	if err != nil {
		t.Fatalf("list tracked files under %s: %v", root, err)
	}
	return scanPaths(t, root, paths, blocked)
}

// scanPaths runs the production scan over the listed paths of root.
func scanPaths(t *testing.T, root string, paths []string, blocked map[string]bool) []Finding {
	t.Helper()
	got, err := Scan(os.DirFS(root), paths, DefaultRules(), blocked, DefaultAllow())
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	return got
}

// trackedFiles lists the files git would carry in root: the index plus
// untracked files that are not ignored. A linked worktree has a .git file, so
// nothing here walks directories or looks for a .git directory.
func trackedFiles(root string) ([]string, error) {
	cmd := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files in %s: %w", root, err)
	}
	var paths []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// runGit runs a git command in root and stops the test when it fails.
func runGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
}

// repoRoot walks up from the test's working directory to the checkout that
// holds go.mod, so the scan always covers the whole repository.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("working directory: %v", err)
	}
	for {
		_, err := os.Stat(filepath.Join(dir, "go.mod"))
		switch {
		case err == nil:
			return dir
		case !errors.Is(err, fs.ErrNotExist):
			t.Fatalf("stat go.mod: %v", err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's working directory")
		}
		dir = parent
	}
}
