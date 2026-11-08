// Package ci pins the repository's gate definitions to each other: the
// Makefile gate target and the landing workflow that runs it (hm-7cv).
package ci

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const gateWorkflow = ".forgejo/workflows/gate.yml"

// TestMakefileGatePrerequisites: the gate target runs lint and then test, the
// landing gate's command. Any other list, or a missing target, is a finding.
func TestMakefileGatePrerequisites(t *testing.T) {
	got := makePrerequisites(t, "gate")
	want := []string{"lint", "test"}
	if !slices.Equal(got, want) {
		t.Fatalf("Makefile gate prerequisites = %q, want %q", got, want)
	}
}

// TestMakefilePhonyListsGate: gate has no recipe, so it runs only when make
// does not mistake a file named gate for the target.
func TestMakefilePhonyListsGate(t *testing.T) {
	if phony := phonyTargets(t); !slices.Contains(phony, "gate") {
		t.Fatalf("Makefile .PHONY does not list gate: %q", phony)
	}
}

// TestGateWorkflowRunsMakeLintTest: the landing workflow runs one command, and
// it is the gate command.
func TestGateWorkflowRunsMakeLintTest(t *testing.T) {
	const want = "make lint test"
	if got := workflowRunStep(t, gateWorkflow); got != want {
		t.Fatalf("%s runs %q, want %q", gateWorkflow, got, want)
	}
}

// TestGateWorkflowMatchesMakefileGate: the workflow's make command and the
// Makefile gate target name the same prerequisites, so editing one side alone
// leaves a red test rather than two gates that disagree.
func TestGateWorkflowMatchesMakefileGate(t *testing.T) {
	run := workflowRunStep(t, gateWorkflow)
	command, ok := strings.CutPrefix(run, "make ")
	if !ok {
		t.Fatalf("%s runs %q, not a make command", gateWorkflow, run)
	}
	got, want := strings.Fields(command), makePrerequisites(t, "gate")
	if !slices.Equal(got, want) {
		t.Fatalf("%s runs make %q, Makefile gate needs %q", gateWorkflow, got, want)
	}
}

// makePrerequisites returns the prerequisites of target across every
// column-zero Makefile line that defines it: make merges the rules, so a
// second line is a prerequisite too.
func makePrerequisites(t *testing.T, target string) []string {
	t.Helper()
	prefix := target + ":"
	var out []string
	found := false
	for _, line := range strings.Split(readRepoFile(t, "Makefile"), "\n") {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			found = true
			out = append(out, strings.Fields(rest)...)
		}
	}
	if !found {
		t.Fatalf("Makefile has no %s target", target)
	}
	return out
}

// phonyTargets returns the targets named on the Makefile's .PHONY lines.
func phonyTargets(t *testing.T) []string {
	t.Helper()
	var out []string
	found := false
	for _, line := range strings.Split(readRepoFile(t, "Makefile"), "\n") {
		if rest, ok := strings.CutPrefix(line, ".PHONY:"); ok {
			found = true
			out = append(out, strings.Fields(rest)...)
		}
	}
	if !found {
		t.Fatal("Makefile has no .PHONY line")
	}
	return out
}

// workflowRunStep returns the command of the single run step in the workflow
// at name. No run step, several, or a block step is a finding: this test pins
// the one command the landing gate runs.
func workflowRunStep(t *testing.T, name string) string {
	t.Helper()
	var runs []string
	for _, line := range strings.Split(readRepoFile(t, name), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		for _, prefix := range []string{"- run:", "run:"} {
			if rest, ok := strings.CutPrefix(trimmed, prefix); ok {
				runs = append(runs, strings.TrimSpace(rest))
				break
			}
		}
	}
	if len(runs) != 1 {
		t.Fatalf("%s has %d run steps, want exactly 1", name, len(runs))
	}
	return runs[0]
}

// readRepoFile reads name from the checkout that holds this test.
func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot(t), name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// repoRoot walks up from the test's working directory to the checkout root.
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
