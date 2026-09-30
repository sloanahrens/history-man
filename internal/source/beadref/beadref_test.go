package beadref

import (
	"slices"
	"testing"
)

func TestIDs(t *testing.T) {
	got := IDs("land: polecat/q/gt-1ps62+nonce (hm-1g5.9); read-only; zz-foo; gt-1ps62 again", Set([]string{"gt", "hm"}))
	if !slices.Equal(got, []string{"gt-1ps62", "hm-1g5.9"}) {
		t.Fatalf("%v", got)
	}
}

func TestIDsKnownPrefixesOnly(t *testing.T) {
	got := IDs("fix (hm-1g5.2) and claude-quq; read-only, gt-a6g, gt-a6g again, om-cwy, hm-x", Set([]string{"hm", "gt", "claude"}))
	if want := []string{"hm-1g5.2", "claude-quq", "gt-a6g"}; !slices.Equal(got, want) {
		t.Fatalf("%v; want %v", got, want)
	}
}
