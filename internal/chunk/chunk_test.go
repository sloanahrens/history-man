package chunk

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
)

func TestShortUnitsPassThrough(t *testing.T) {
	cs := Split([]model.Unit{
		{Text: "one", Provenance: model.Provenance{Field: "description"}},
		{Text: "two", Provenance: model.Provenance{Field: "comment:1"}},
	})
	if len(cs) != 2 || cs[0].Ordinal != 0 || cs[1].Ordinal != 1 || cs[1].Provenance.Field != "comment:1" {
		t.Fatalf("%+v", cs)
	}
}

func TestLongUnitSplitsWithOverlap(t *testing.T) {
	para := strings.Repeat("word ", 300) // 1500 chars
	text := para + "\n\n" + para + "\n\n" + para
	cs := Split([]model.Unit{{Text: text, Provenance: model.Provenance{Field: "notes:Log"}}})
	if len(cs) < 3 {
		t.Fatalf("got %d chunks", len(cs))
	}
	for i, c := range cs {
		if len(c.Text) > MaxChild+Overlap+2 { // tail + "\n\n" separator + a full segment
			t.Fatalf("chunk %d is %d chars", i, len(c.Text))
		}
		if c.Provenance.Field != "notes:Log" {
			t.Fatal("provenance must carry to every piece")
		}
		if i > 0 && !strings.HasPrefix(c.Text, cs[i-1].Text[len(cs[i-1].Text)-Overlap:][:50]) {
			t.Fatalf("chunk %d does not start with the previous tail", i)
		}
	}
}

func TestEmptyUnitsDropped(t *testing.T) {
	if cs := Split([]model.Unit{{Text: "  \n"}, {Text: "x"}}); len(cs) != 1 {
		t.Fatalf("%+v", cs)
	}
}

func TestWindowShortBodyUnchanged(t *testing.T) {
	w, tr := Window("short body", "body")
	if w != "short body" || tr {
		t.Fatal("must not window short bodies")
	}
}

func TestWindowCentresOnChild(t *testing.T) {
	body := strings.Repeat("a", 6000) + "\n\nNEEDLE paragraph\n\n" + strings.Repeat("b", 6000)
	w, tr := Window(body, "NEEDLE paragraph")
	if !tr || len(w) > MaxParent || !strings.Contains(w, "NEEDLE") {
		t.Fatalf("truncated=%v len=%d", tr, len(w))
	}
}

func TestGolden(t *testing.T) {
	in, _ := os.ReadFile("testdata/long_notes.txt")
	got := Split([]model.Unit{{Text: string(in), Provenance: model.Provenance{Field: "notes"}}})
	if os.Getenv("UPDATE_GOLDEN") != "" {
		b, _ := json.MarshalIndent(got, "", "  ")
		os.WriteFile("testdata/long_notes.golden.json", b, 0o644)
	}
	want, _ := os.ReadFile("testdata/long_notes.golden.json")
	b, _ := json.MarshalIndent(got, "", "  ")
	if string(b) != string(want) {
		t.Fatal("golden mismatch; run with UPDATE_GOLDEN=1 after reviewing the diff")
	}
}
