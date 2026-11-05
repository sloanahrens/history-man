// Package hygiene checks what the repository's tree is allowed to carry. The
// operator does not want their personal name or email in the sources, docs or
// fixtures; TestNoOperatorNameInTree keeps the scrub in hm-jc2 from regressing.
package hygiene

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// forbidden lists the strings that carry the operator's name. The match is
// case-insensitive, so "sloan" also catches "Sloan", "sloan.ahrens",
// "/Users/sloan", "sloanahrens" and a lower-case role or branch such as
// "crew/sloan" — the forms the scrub in hm-jc2 removed. "bildit" is the
// company name, removed for the same reason.
var forbidden = []string{"sloan", "bildit"}

// skipDirs are trees that are not the repository's own text: history, and the
// dependency trees a checkout may vendor.
var skipDirs = map[string]bool{".git": true, "node_modules": true, "vendor": true}

// allowEntry excuses one substring in one file or directory tree. A path
// prefix that names a directory ends in "/". An empty Reason, an empty Excuse
// or an entry that matches no line fails TestAllowlistEntriesAreUsedAndJustified.
type allowEntry struct {
	PathPrefix string
	Excuse     string
	Reason     string
}

// allowlist excuses the operator's GitHub account where it must appear: the
// module path and every import and URL of it. Renaming the module is a
// separate decision, so those lines stay.
var allowlist = []allowEntry{
	{"go.mod", "sloanahrens", "the module path is the operator's GitHub account; renaming the module is a separate decision"},
	{"", "github.com/sloanahrens/", "import paths and URLs under the operator's GitHub account; renaming the module is a separate decision"},
	{"internal/hygiene/hygiene_test.go", "sloan", "the rule must spell the name it forbids"},
	{"internal/hygiene/hygiene_test.go", "bildit", "the rule must spell the company name it forbids"},
}

// finding is one line of one text file that carries a forbidden string.
type finding struct {
	Path string
	Line int
	Text string
}

// TestNoOperatorNameInTree fails when any text file under the repository root
// carries the operator's name outside the allowlist, naming the file and line.
func TestNoOperatorNameInTree(t *testing.T) {
	root := repoRoot(t)
	got, err := findings(root, allowlist)
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	for _, f := range got {
		t.Errorf("%s:%d carries the operator's name: %s", f.Path, f.Line, f.Text)
	}
}

// TestScanReportsFixtureWithTheName proves the check is live: a temporary tree
// holding a fixture with the full name yields a finding that names that file
// and line. The repository test above runs the same scan, so a real fixture
// added to the tree reddens it the same way.
func TestScanReportsFixtureWithTheName(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "fixture.notes"), []byte("author: Sloan Ahrens\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := findings(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Path != "fixture.notes" || got[0].Line != 1 {
		t.Fatalf("findings %+v; want fixture.notes:1", got)
	}
}

// TestScanSkipsBinaryAndAllowlistedLines holds the scan to the two ways a hit
// can be absent: a binary file is not text, and an allowlisted line is not a
// finding.
func TestScanSkipsBinaryAndAllowlistedLines(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string][]byte{
		"binary.bin":  []byte("sloan\x00more"),
		"notes.txt":   []byte("author: sloan ahrens\n"),
		"innocent.md": []byte("nothing to see\n"),
	} {
		if err := os.WriteFile(filepath.Join(root, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := findings(root, []allowEntry{{"notes.txt", "author: sloan", "the fixture is a test operator"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("findings %+v; want none", got)
	}
}

// TestAllowlistEntriesAreUsedAndJustified runs the real table over the real
// tree: every entry needs a reason, an excuse, and at least one line to excuse.
func TestAllowlistEntriesAreUsedAndJustified(t *testing.T) {
	root := repoRoot(t)
	lines, err := scan(root)
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	for _, problem := range checkAllowlist(lines, allowlist) {
		t.Error(problem)
	}
}

// TestAllowlistValidationRejectsBadEntries drives the refusal branches: an
// entry with no reason, one with no excuse (which would excuse every line), and
// one that has outlived its match all fail; a used, justified entry passes.
func TestAllowlistValidationRejectsBadEntries(t *testing.T) {
	lines := []finding{{Path: "a.go", Line: 1, Text: "author: sloan"}}
	for _, tc := range []struct {
		name  string
		allow []allowEntry
		want  string
	}{
		{"empty reason", []allowEntry{{"a.go", "sloan", ""}}, "has no reason"},
		{"empty excuse", []allowEntry{{"a.go", "", "why"}}, "has no excuse"},
		{"matches nothing", []allowEntry{{"a.go", "bildit", "why"}}, "excuses no line"},
		{"used and justified", []allowEntry{{"a.go", "sloan", "why"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(checkAllowlist(lines, tc.allow), "\n")
			if tc.want == "" {
				if got != "" {
					t.Fatalf("problems:\n%s", got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("problems %q; want %q", got, tc.want)
			}
		})
	}
}

// findings returns the lines under root that carry a forbidden string and that
// no allowlist entry excuses.
func findings(root string, allow []allowEntry) ([]finding, error) {
	all, err := scan(root)
	if err != nil {
		return nil, err
	}
	var out []finding
	for _, f := range all {
		if !excused(f, allow) {
			out = append(out, f)
		}
	}
	return out, nil
}

// scan returns every line of every text file under root that carries a
// forbidden string. A read or walk error is returned, never read as a clean
// tree.
func scan(root string) ([]finding, error) {
	var out []finding
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for i, text := range strings.Split(string(data), "\n") {
			if carriesForbidden(text) {
				out = append(out, finding{Path: filepath.ToSlash(rel), Line: i + 1, Text: strings.TrimSpace(text)})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func carriesForbidden(text string) bool {
	lower := strings.ToLower(text)
	for _, f := range forbidden {
		if strings.Contains(lower, f) {
			return true
		}
	}
	return false
}

func excused(f finding, allow []allowEntry) bool {
	for _, e := range allow {
		if e.Excuse == "" || !underPath(f.Path, e.PathPrefix) {
			continue
		}
		if strings.Contains(strings.ToLower(f.Text), strings.ToLower(e.Excuse)) {
			return true
		}
	}
	return false
}

// underPath reports whether path is the entry's file or sits under its
// directory prefix. A bare prefix does not match a longer file name, so
// "go.mod" never excuses "go.mod.bak".
func underPath(path, prefix string) bool {
	if prefix == "" {
		return true
	}
	return path == prefix || (strings.HasSuffix(prefix, "/") && strings.HasPrefix(path, prefix))
}

// checkAllowlist returns the problems that stop each entry from doing its job.
func checkAllowlist(lines []finding, allow []allowEntry) []string {
	var problems []string
	for i, e := range allow {
		if strings.TrimSpace(e.Reason) == "" {
			problems = append(problems, fmt.Sprintf("entry %d (%q, %q) has no reason", i, e.PathPrefix, e.Excuse))
		}
		if strings.TrimSpace(e.Excuse) == "" {
			problems = append(problems, fmt.Sprintf("entry %d (%q) has no excuse", i, e.PathPrefix))
			continue
		}
		used := false
		for _, f := range lines {
			if underPath(f.Path, e.PathPrefix) && strings.Contains(strings.ToLower(f.Text), strings.ToLower(e.Excuse)) {
				used = true
				break
			}
		}
		if !used {
			problems = append(problems, fmt.Sprintf("entry %d (%q, %q) excuses no line in the tree", i, e.PathPrefix, e.Excuse))
		}
	}
	return problems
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
			t.Fatalf("stat %s: %v", filepath.Join(dir, "go.mod"), err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's working directory")
		}
		dir = parent
	}
}
