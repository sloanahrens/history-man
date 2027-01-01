package eval

import (
	"bytes"
	"fmt"
	"io"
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

// goldenRigMessages parses golden JSONL from r and returns the rig-rule
// messages for its cases. A parse that yields no case is an error, so an
// empty file cannot pass as clean.
func goldenRigMessages(r io.Reader, name string) ([]string, error) {
	cases, err := internaleval.Parse(r, name)
	if err != nil {
		return nil, err
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("%s holds no cases", name)
	}
	return unreachable(cases), nil
}

func TestBuiltinGoldenNamesReachableRigs(t *testing.T) {
	t.Parallel()
	msgs, err := goldenRigMessages(bytes.NewReader(Golden()), "builtin golden.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range msgs {
		t.Error(msg)
	}
}

// TestBuiltinGoldenCoversRigs pins that the embedded golden file expects a
// record from each rig added from the query log, so a retrieval change that
// drops their history lowers the score.
func TestBuiltinGoldenCoversRigs(t *testing.T) {
	t.Parallel()
	cases, err := internaleval.Parse(bytes.NewReader(Golden()), "builtin golden.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, rig := range []string{"mango", "fractals", "beaver", "pe"} {
		t.Run(rig, func(t *testing.T) {
			t.Parallel()
			for _, c := range cases {
				for _, id := range c.Expected {
					if r, _, ok := strings.Cut(id, ":"); ok && r == rig {
						return
					}
				}
			}
			t.Errorf("builtin golden.jsonl has no case expecting a %s record", rig)
		})
	}
}

func TestGoldenRigCheckRejectsEmptyParse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"no cases", "# only a comment\n", "empty.jsonl holds no cases"},
		{"bad json", "{not json}\n", "empty.jsonl:1:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := goldenRigMessages(strings.NewReader(tc.in), "empty.jsonl")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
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
