package eval

import (
	"bytes"
	"strings"
	"testing"

	internaleval "github.com/sloanahrens/history-man/internal/eval"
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

func TestBuiltinGoldenNamesReachableRigs(t *testing.T) {
	t.Parallel()
	cases, err := internaleval.Parse(bytes.NewReader(Golden()), "builtin golden.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		rigs := map[string]bool{}
		for _, r := range c.Filters.Rigs {
			rigs[r] = true
		}
		for _, id := range c.Expected {
			if strings.HasPrefix(id, ".claude:claude-") {
				t.Errorf("line %d: %q names a bead in the retired .claude rig; its beads are in claude-beads", c.Line, id)
			}
			if strings.HasPrefix(id, ".claude:docs/") && !rigs[".claude"] {
				t.Errorf("line %d: expects %q but its rig filter lacks .claude", c.Line, id)
			}
			if len(rigs) > 0 {
				rig, _, ok := strings.Cut(id, ":")
				if !ok || !rigs[rig] {
					t.Errorf("line %d: expects %q whose rig is outside the rig filter %v", c.Line, id, c.Filters.Rigs)
				}
			}
		}
	}
}
