package eval

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	internaleval "github.com/sloanahrens/history-man/internal/eval"
	"github.com/sloanahrens/history-man/internal/model"
)

func TestBuiltinGoldenParses(t *testing.T) {
	t.Parallel()
	cases, err := internaleval.Parse(bytes.NewReader(Golden()), "builtin golden.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("embedded golden.jsonl holds no cases")
	}
}

// unreachable returns one message per expected id that breaks a rig rule:
// a bead in the retired .claude rig; a .claude doc without a .claude rig
// filter; an id whose rig is outside the case's non-empty rig filter.
func unreachable(cases []internaleval.Case) []string {
	var msgs []string
	for _, c := range cases {
		rigs := map[string]bool{}
		for _, r := range c.Filters.Rigs {
			rigs[r] = true
		}
		for _, id := range c.Expected {
			if strings.HasPrefix(id, ".claude:claude-") {
				msgs = append(msgs, fmt.Sprintf("line %d: %q names a bead in the retired .claude rig; its beads are in claude-beads", c.Line, id))
			}
			if strings.HasPrefix(id, ".claude:docs/") && !rigs[".claude"] {
				msgs = append(msgs, fmt.Sprintf("line %d: expects %q but its rig filter lacks .claude", c.Line, id))
			}
			if len(rigs) > 0 {
				rig, _, ok := strings.Cut(id, ":")
				if !ok || !rigs[rig] {
					msgs = append(msgs, fmt.Sprintf("line %d: expects %q whose rig is outside the rig filter %v", c.Line, id, c.Filters.Rigs))
				}
			}
		}
	}
	return msgs
}

func TestBuiltinGoldenNamesReachableRigs(t *testing.T) {
	t.Parallel()
	cases, err := internaleval.Parse(bytes.NewReader(Golden()), "builtin golden.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("embedded golden.jsonl holds no cases")
	}
	for _, msg := range unreachable(cases) {
		t.Error(msg)
	}
}

func TestGoldenRigRules(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		c    internaleval.Case
		want []string
	}{
		{
			name: "bead in retired rig",
			c:    internaleval.Case{Line: 1, Expected: []string{".claude:claude-x"}},
			want: []string{`line 1: ".claude:claude-x" names a bead in the retired .claude rig; its beads are in claude-beads`},
		},
		{
			name: "claude doc without rig filter",
			c:    internaleval.Case{Line: 1, Expected: []string{".claude:docs/a.md"}},
			want: []string{`line 1: expects ".claude:docs/a.md" but its rig filter lacks .claude`},
		},
		{
			name: "id outside rig filter",
			c:    internaleval.Case{Line: 1, Expected: []string{"gastown:gt-x"}, Filters: model.Filter{Rigs: []string{"devops"}}},
			want: []string{`line 1: expects "gastown:gt-x" whose rig is outside the rig filter [devops]`},
		},
		{
			name: "good case",
			c:    internaleval.Case{Line: 1, Expected: []string{"claude-beads:claude-x", ".claude:docs/a.md"}, Filters: model.Filter{Rigs: []string{"claude-beads", ".claude"}}},
			want: nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := unreachable([]internaleval.Case{tc.c})
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
