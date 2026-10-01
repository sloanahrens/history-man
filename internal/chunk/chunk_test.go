package chunk

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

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
		if i > 0 && !strings.HasPrefix(c.Text, cs[i-1].Text[len(cs[i-1].Text)-Overlap:]) {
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

func TestWindowLocatesChildAcrossSyntheticSeparator(t *testing.T) {
	// Split can flush a piece mid-paragraph (a sentence or hard cut) and carry
	// its tail into the next piece joined by a synthetic "\n\n"; the source
	// body has whatever whitespace was actually there instead (here a plain
	// space). Window must still find the real anchor instead of falling back
	// to byte 0, which would silently window the wrong part of the document.
	lead := strings.Repeat("a", 10000)
	trail := strings.Repeat("b", 10000)
	body := lead + "policy. Compounding the problem" + trail
	child := "policy. \n\nCompounding the problem"
	w, tr := Window(body, child)
	if !tr {
		t.Fatal("expected truncated=true for a body over MaxParent")
	}
	if len(w) > MaxParent {
		t.Fatalf("window exceeds MaxParent: %d", len(w))
	}
	if !strings.Contains(w, "Compounding the problem") {
		t.Fatal("window fell back to byte 0 instead of locating the child across the synthetic separator")
	}
}

func TestSplitPreservesMultibyteAtCutBoundaries(t *testing.T) {
	// "é" is a 2-byte UTF-8 rune. Place one straddling the MaxChild=1600 hard-
	// cut byte offset, and a second one straddling the Overlap=200-byte tail
	// that lastN carries into the next piece. Neither cut point may split a
	// rune, or the resulting chunk is invalid UTF-8 (Postgres would reject
	// the insert, and json.Marshal would silently mask it as U+FFFD).
	marker := "é"
	before := strings.Repeat("a", MaxChild-1) // marker starts at byte 1599, straddles the 1600 cut
	after := strings.Repeat("b", 1000)
	para1 := before + marker + after
	tailMarker := strings.Repeat("c", Overlap-1) + marker + strings.Repeat("d", 50) // straddles the 200-byte tail cut
	text := para1 + "\n\n" + tailMarker

	cs := Split([]model.Unit{{Text: text, Provenance: model.Provenance{Field: "notes:Log"}}})
	if len(cs) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(cs))
	}
	for i, c := range cs {
		if !utf8.ValidString(c.Text) {
			t.Fatalf("chunk %d contains invalid UTF-8 (a rune was split at a cut point): %q", i, c.Text)
		}
		if strings.ContainsRune(c.Text, utf8.RuneError) {
			t.Fatalf("chunk %d contains the UTF-8 replacement rune: %q", i, c.Text)
		}
	}
}

func TestGolden(t *testing.T) {
	in, err := os.ReadFile("testdata/long_notes.txt")
	if err != nil {
		t.Fatalf("reading testdata/long_notes.txt: %v", err)
	}
	got := Split([]model.Unit{{Text: string(in), Provenance: model.Provenance{Field: "notes"}}})
	b, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatalf("marshaling golden output: %v", err)
	}
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile("testdata/long_notes.golden.json", b, 0o644); err != nil {
			t.Fatalf("writing golden file: %v", err)
		}
	}
	want, err := os.ReadFile("testdata/long_notes.golden.json")
	if err != nil {
		t.Fatalf("reading testdata/long_notes.golden.json: %v", err)
	}
	if string(b) != string(want) {
		t.Fatal("golden mismatch; run with UPDATE_GOLDEN=1 after reviewing the diff")
	}
}

func TestWindowNHonoursACallerCap(t *testing.T) {
	body := strings.Repeat("a", 6000) + "\n\nNEEDLE paragraph\n\n" + strings.Repeat("b", 6000)
	w, tr := WindowN(body, "NEEDLE paragraph", 1000)
	if !tr || len(w) > 1000 || !strings.Contains(w, "NEEDLE paragraph") {
		t.Fatalf("truncated=%v len=%d", tr, len(w))
	}
	if w, tr := WindowN("short", "short", 1000); w != "short" || tr {
		t.Fatal("a body under the cap is returned whole")
	}
}

func TestWindowNTinyCapNeverPanicsOrSplitsARune(t *testing.T) {
	body := strings.Repeat("é", 50) + "\n\nNEEDLE\n\n" + strings.Repeat("日", 50)
	for max := 1; max <= 12; max++ {
		w, tr := WindowN(body, "NEEDLE", max)
		if !tr || len(w) > max || !utf8.ValidString(w) {
			t.Fatalf("max %d: truncated=%v len=%d valid=%v", max, tr, len(w), utf8.ValidString(w))
		}
	}
}
