package source_test

import (
	"testing"

	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/source/beads"
	"github.com/sloanahrens/history-man/internal/source/commits"
	"github.com/sloanahrens/history-man/internal/source/docs"
	"github.com/sloanahrens/history-man/internal/source/verdicts"
)

// Only the git sources are GitReaders; beads and docs must not be mistaken for one.
func TestGitReader(t *testing.T) {
	for _, s := range []source.Source{&commits.Commits{}, &verdicts.Verdicts{}} {
		gr, ok := s.(source.GitReader)
		if !ok || !gr.ReadsGit() {
			t.Fatalf("%s: want a GitReader reporting true", s.Name())
		}
	}
	for _, s := range []source.Source{beads.Beads{}, docs.Docs{}} {
		if _, ok := s.(source.GitReader); ok {
			t.Fatalf("%s: want not a GitReader", s.Name())
		}
	}
}
