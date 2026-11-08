package ci

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	postLandCopy   = "ci/post-land.workflow.yml"
	postLandLive   = ".forgejo/workflows/post-land.yml"
	postLandStatus = "post-land / check (push)"
)

// TestPostLandWorkflow pins the post-land workflow text: its name and job key
// (which together are the status context the rig setting points at), its
// trigger, runner and the one command it runs.
func TestPostLandWorkflow(t *testing.T) {
	raw := readRepoFile(t, postLandCopy)
	lines := workflowLines(raw)

	t.Run("header comment", func(t *testing.T) {
		var header []string
		for _, line := range strings.Split(raw, "\n") {
			if !strings.HasPrefix(line, "#") {
				break
			}
			header = append(header, line)
		}
		if len(header) == 0 {
			t.Fatal("no header comment")
		}
		joined := strings.Join(header, "\n")
		for _, want := range []string{postLandLive, "merge_queue.post_land_status_context"} {
			if !strings.Contains(joined, want) {
				t.Errorf("header comment does not name %s", want)
			}
		}
	})

	t.Run("top-level keys", func(t *testing.T) {
		got, want := topLevelKeys(t, lines), []string{"name", "on", "jobs"}
		if !slices.Equal(got, want) {
			t.Fatalf("top-level keys = %q, want %q", got, want)
		}
		if got := mappingValue(t, lines, topLevelIndex(t, lines, "name")); got != "post-land" {
			t.Fatalf("name = %q, want post-land", got)
		}
	})

	t.Run("trigger", func(t *testing.T) {
		onIdx := topLevelIndex(t, lines, "on")
		if got, want := childKeys(t, lines, onIdx), []string{"push"}; !slices.Equal(got, want) {
			t.Fatalf("on: keys = %q, want %q", got, want)
		}
		pushIdx := childIndex(t, lines, onIdx, "push")
		if got, want := childKeys(t, lines, pushIdx), []string{"branches"}; !slices.Equal(got, want) {
			t.Fatalf("push: keys = %q, want %q", got, want)
		}
		branchesIdx := childIndex(t, lines, pushIdx, "branches")
		if got, want := parseList(mappingValue(t, lines, branchesIdx)), []string{"main"}; !slices.Equal(got, want) {
			t.Fatalf("push branches = %q, want %q", got, want)
		}
	})

	t.Run("job", func(t *testing.T) {
		jobIdx := childIndex(t, lines, topLevelIndex(t, lines, "jobs"), "check")
		if got, want := childKeys(t, lines, jobIdx), []string{"runs-on", "steps"}; !slices.Equal(got, want) {
			t.Fatalf("check job keys = %q, want %q", got, want)
		}
		if got := mappingValue(t, lines, childIndex(t, lines, jobIdx, "runs-on")); got != "ci-base" {
			t.Fatalf("runs-on = %q, want ci-base", got)
		}
	})

	t.Run("steps", func(t *testing.T) {
		jobIdx := childIndex(t, lines, topLevelIndex(t, lines, "jobs"), "check")
		steps := parseSteps(t, lines, childIndex(t, lines, jobIdx, "steps"))

		var checkouts, makeGate int
		fetchesTags := false
		for _, step := range steps {
			if strings.HasPrefix(step["uses"], "actions/checkout@") {
				checkouts++
				if got := unquote(step["fetch-depth"]); got != "0" {
					t.Errorf("checkout fetch-depth = %q, want 0", got)
				}
			}
			if unquote(step["fetch-tags"]) == "true" || strings.Contains(step["run"], "--tags") {
				fetchesTags = true
			}
			if step["run"] == "make gate" {
				makeGate++
			}
		}
		if checkouts != 1 {
			t.Errorf("checkout steps = %d, want 1", checkouts)
		}
		if !fetchesTags {
			t.Error("no step fetches tags; the Makefile stamps git describe --tags")
		}
		if makeGate != 1 {
			t.Errorf("steps running make gate = %d, want 1", makeGate)
		}
	})

	t.Run("no concurrency and no credentials", func(t *testing.T) {
		for _, line := range lines {
			lower := strings.ToLower(line.text)
			for _, word := range []string{"concurrency", "secrets.", "${{", "token", "password", "credential", "secret"} {
				if strings.Contains(lower, word) {
					t.Errorf("%q contains %q", line.text, word)
				}
			}
		}
	})

	t.Run("status context", func(t *testing.T) {
		name := mappingValue(t, lines, topLevelIndex(t, lines, "name"))
		job := childKeys(t, lines, topLevelIndex(t, lines, "jobs"))[0]
		if got := name + " / " + job + " (push)"; got != postLandStatus {
			t.Fatalf("status context = %q, want %q", got, postLandStatus)
		}
	})
}

// TestPostLandWorkflowMirrorsLiveCopy: once the operator commits the live
// workflow file, it must be the same bytes as the copy in ci. The mirror does
// not exist yet (committing it is the operator's step), so its absence is the
// expected state; any other read error is a finding.
//
// The rig setting merge_queue.post_land_status_context lives outside the
// repository, so no test here can read it.
func TestPostLandWorkflowMirrorsLiveCopy(t *testing.T) {
	want, err := os.ReadFile(filepath.Join(repoRoot(t), postLandCopy))
	if err != nil {
		t.Fatalf("read %s: %v", postLandCopy, err)
	}
	got, err := os.ReadFile(filepath.Join(repoRoot(t), postLandLive))
	if errors.Is(err, fs.ErrNotExist) {
		t.Logf("%s is not committed yet; commit it from %s", postLandLive, postLandCopy)
		return
	}
	if err != nil {
		t.Fatalf("read %s: %v", postLandLive, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from %s; commit the copy verbatim", postLandLive, postLandCopy)
	}
}

// yamlLine is one content line of a workflow: its indentation and trimmed
// text. Blank lines and comments are dropped.
type yamlLine struct {
	indent int
	text   string
}

func workflowLines(raw string) []yamlLine {
	var out []yamlLine
	for _, rawLine := range strings.Split(raw, "\n") {
		text := strings.TrimSpace(rawLine)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		out = append(out, yamlLine{indent: len(rawLine) - len(strings.TrimLeft(rawLine, " ")), text: text})
	}
	return out
}

// blockEnd returns the index of the first line after i that is not nested
// under it.
func blockEnd(lines []yamlLine, i int) int {
	for j := i + 1; j < len(lines); j++ {
		if lines[j].indent <= lines[i].indent {
			return j
		}
	}
	return len(lines)
}

// childIndices returns the indices of the lines directly under i: those at the
// smallest indentation found between i and its block end.
func childIndices(lines []yamlLine, i int) []int {
	end := blockEnd(lines, i)
	min := -1
	for j := i + 1; j < end; j++ {
		if min == -1 || lines[j].indent < min {
			min = lines[j].indent
		}
	}
	var out []int
	for j := i + 1; j < end; j++ {
		if lines[j].indent == min {
			out = append(out, j)
		}
	}
	return out
}

func keyOf(t *testing.T, text string) string {
	t.Helper()
	key, _, ok := strings.Cut(text, ":")
	if !ok {
		t.Fatalf("%q is not a key: value line", text)
	}
	return strings.TrimSpace(key)
}

func topLevelKeys(t *testing.T, lines []yamlLine) []string {
	t.Helper()
	var out []string
	for _, line := range lines {
		if line.indent == 0 {
			out = append(out, keyOf(t, line.text))
		}
	}
	return out
}

func topLevelIndex(t *testing.T, lines []yamlLine, key string) int {
	t.Helper()
	for i, line := range lines {
		if line.indent == 0 && keyOf(t, line.text) == key {
			return i
		}
	}
	t.Fatalf("%s has no top-level %s:", postLandCopy, key)
	return -1
}

func childKeys(t *testing.T, lines []yamlLine, i int) []string {
	t.Helper()
	var out []string
	for _, j := range childIndices(lines, i) {
		out = append(out, keyOf(t, lines[j].text))
	}
	return out
}

func childIndex(t *testing.T, lines []yamlLine, i int, key string) int {
	t.Helper()
	for _, j := range childIndices(lines, i) {
		if keyOf(t, lines[j].text) == key {
			return j
		}
	}
	t.Fatalf("%s has no %s: under %q", postLandCopy, key, lines[i].text)
	return -1
}

// mappingValue returns the scalar value of the "key: value" line at i.
func mappingValue(t *testing.T, lines []yamlLine, i int) string {
	t.Helper()
	_, value, ok := strings.Cut(lines[i].text, ":")
	if !ok {
		t.Fatalf("%q is not a key: value line", lines[i].text)
	}
	value = strings.TrimSpace(value)
	if value == "" {
		t.Fatalf("%q has no value", lines[i].text)
	}
	return value
}

// parseSteps returns the fields of each step item under the steps: line at i.
// A nested mapping key such as with: adds its children's fields.
func parseSteps(t *testing.T, lines []yamlLine, i int) []map[string]string {
	t.Helper()
	var out []map[string]string
	for _, start := range childIndices(lines, i) {
		step := map[string]string{}
		addStepField(t, step, strings.TrimPrefix(lines[start].text, "-"))
		for j := start + 1; j < blockEnd(lines, start); j++ {
			addStepField(t, step, lines[j].text)
		}
		out = append(out, step)
	}
	return out
}

func addStepField(t *testing.T, step map[string]string, text string) {
	t.Helper()
	key, value, ok := strings.Cut(text, ":")
	if !ok {
		t.Fatalf("step line %q is not key: value", strings.TrimSpace(text))
	}
	key, value = strings.TrimSpace(key), strings.TrimSpace(value)
	if value == "" {
		return
	}
	step[key] = value
}

func unquote(value string) string {
	return strings.Trim(value, `"'`)
}

// parseList reads a flow sequence such as ["main"] into its items.
func parseList(value string) []string {
	value = strings.TrimSpace(value)
	value = strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
	var out []string
	for _, item := range strings.Split(value, ",") {
		if item = unquote(strings.TrimSpace(item)); item != "" {
			out = append(out, item)
		}
	}
	return out
}
