package eval

import (
	"bytes"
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
