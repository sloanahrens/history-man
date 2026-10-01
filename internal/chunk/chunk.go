// Package chunk splits documents into children at natural boundaries and
// then by size. Limits are bytes (tokens ≈ bytes/4); no tokenizer.
package chunk

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sloanahrens/history-man/internal/model"
)

const (
	MaxChild  = 1600
	Overlap   = 200
	MaxParent = 8000
)

func Split(units []model.Unit) []model.Chunk {
	var out []model.Chunk
	for _, u := range units {
		text := strings.TrimSpace(u.Text)
		if text == "" {
			continue
		}
		for _, piece := range splitSize(text) {
			out = append(out, model.Chunk{Ordinal: len(out), Text: piece, Provenance: u.Provenance})
		}
	}
	return out
}

// splitSize returns pieces ≤ MaxChild (+Overlap of carried tail), preferring
// paragraph breaks, then sentence ends, then a hard cut.
func splitSize(text string) []string {
	if len(text) <= MaxChild {
		return []string{text}
	}
	var pieces []string
	var cur strings.Builder
	// carried tracks whether cur currently opens with an overlap tail carried
	// from the previous piece. That tail can legitimately start with a
	// whitespace byte (it's an arbitrary substring, not word-aligned), so a
	// flush of a carried buffer must trim only the trailing separator we
	// added — TrimSpace would eat that leading byte and break the invariant
	// that the next piece starts with exactly the previous piece's tail.
	carried := false
	flush := func() {
		s := cur.String()
		if carried {
			s = strings.TrimRight(s, " \t\r\n")
		} else {
			s = strings.TrimSpace(s)
		}
		if s != "" {
			pieces = append(pieces, s)
		}
		cur.Reset()
	}
	for _, para := range strings.Split(text, "\n\n") {
		for _, seg := range splitHard(para) {
			if cur.Len()+len(seg)+2 > MaxChild && cur.Len() > 0 {
				// Carry the tail of the flushed piece so the next piece starts with
				// exactly the text the previous one ended with (the test asserts this).
				var tail string
				if carried {
					tail = lastN(strings.TrimRight(cur.String(), " \t\r\n"), Overlap)
				} else {
					tail = lastN(strings.TrimSpace(cur.String()), Overlap)
				}
				flush()
				cur.WriteString(tail)
				cur.WriteString("\n\n")
				carried = true
			}
			cur.WriteString(seg)
			cur.WriteString("\n\n")
		}
	}
	flush()
	return pieces
}

// splitHard breaks a paragraph over MaxChild at sentence ends, else hard.
func splitHard(p string) []string {
	if len(p) <= MaxChild {
		return []string{p}
	}
	var out []string
	for len(p) > MaxChild {
		cut := lastSentenceEnd(p[:MaxChild])
		if cut < MaxChild/2 {
			cut = MaxChild
		}
		cut = runeBoundaryBack(p, cut)
		out = append(out, strings.TrimSpace(p[:cut]))
		p = strings.TrimSpace(p[cut:])
	}
	if p != "" {
		out = append(out, p)
	}
	return out
}

// lastSentenceEnd returns the byte index right after the whitespace that
// follows the last "." in s (covering hard-wrapped prose, which ends
// sentences with ".\n" as often as ". "), or -1 if none is found.
func lastSentenceEnd(s string) int {
	for i := len(s) - 1; i > 0; i-- {
		if !utf8.RuneStart(s[i]) {
			continue
		}
		r, _ := utf8.DecodeRuneInString(s[i:])
		if s[i-1] == '.' && unicode.IsSpace(r) {
			return i
		}
	}
	return -1
}

// lastN returns the last n bytes of s, snapped forward to the next rune
// boundary so a multibyte rune straddling the cut is never split.
func lastN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[runeBoundaryForward(s, len(s)-n):]
}

// runeBoundaryBack returns the largest index <= i (and >= 0) that starts a
// UTF-8 rune in s.
func runeBoundaryBack(s string, i int) int {
	if i <= 0 {
		return 0
	}
	if i >= len(s) {
		i = len(s)
	}
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

// runeBoundaryForward returns the smallest index >= i (and <= len(s)) that
// starts a UTF-8 rune in s.
func runeBoundaryForward(s string, i int) int {
	if i <= 0 {
		return 0
	}
	if i >= len(s) {
		return len(s)
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}

// Window returns body when it fits MaxParent; otherwise the MaxParent-byte
// window around the first occurrence of child, widened to paragraph
// boundaries when that does not exceed the cap.
func Window(body, child string) (string, bool) { return WindowN(body, child, MaxParent) }

// WindowN is Window with a caller-chosen cap of max bytes.
func WindowN(body, child string, max int) (string, bool) {
	if len(body) <= max {
		return body, false
	}
	at, found := locate(body, child)
	if !found {
		at = 0
	}
	start := at + len(child)/2 - max/2
	if start < 0 {
		start = 0
	}
	end := start + max
	if end > len(body) {
		end = len(body)
		start = end - max
	}
	// Snap INWARD to rune boundaries first (start forward, end backward) so
	// the window is always valid UTF-8, then to paragraph boundaries so it
	// never exceeds the cap: move start forward to the next "\n\n" after
	// it (if that keeps the child inside), and end backward to the last
	// "\n\n" before it.
	start = runeBoundaryForward(body, start)
	end = runeBoundaryBack(body, end)
	if end < start {
		// A cap smaller than one rune: nothing valid fits.
		return "", true
	}
	if i := strings.Index(body[start:end], "\n\n"); i >= 0 && start+i+2 <= at {
		start += i + 2
	}
	if j := strings.LastIndex(body[start:end], "\n\n"); j >= 0 && start+j >= at+len(child) {
		end = start + j
	}
	return body[start:end], true
}

// locate finds the byte offset in body where child begins. Split can flush a
// piece mid-paragraph (at a sentence or hard cut) and then carry its tail
// into the next piece joined by a synthetic "\n\n"; the source body has
// whatever whitespace was actually there instead (often ". " or a single
// space), so an exact substring search misses this — the common case for any
// overlapped chunk. Falling back to whitespace-collapsed matching finds the
// real anchor in that case; only a genuinely absent child falls through to
// (0, false).
func locate(body, child string) (int, bool) {
	if at := strings.Index(body, child); at >= 0 {
		return at, true
	}
	normBody, offsets := collapseWhitespace(body)
	normChild, _ := collapseWhitespace(child)
	if normChild == "" {
		return 0, false
	}
	p := strings.Index(normBody, normChild)
	if p < 0 {
		return 0, false
	}
	return offsets[p], true
}

// collapseWhitespace returns a copy of s with every run of whitespace
// collapsed to a single space, plus offsets mapping each byte of the
// returned string back to its byte offset in s.
func collapseWhitespace(s string) (string, []int) {
	var b strings.Builder
	offsets := make([]int, 0, len(s))
	inSpace := false
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				offsets = append(offsets, i)
				inSpace = true
			}
		} else {
			b.WriteString(s[i : i+size])
			for k := 0; k < size; k++ {
				offsets = append(offsets, i+k)
			}
			inSpace = false
		}
		i += size
	}
	return b.String(), offsets
}
