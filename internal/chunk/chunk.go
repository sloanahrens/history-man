// Package chunk splits documents into children at natural boundaries and
// then by size. Limits are characters (tokens ≈ chars/4); no tokenizer.
package chunk

import (
	"strings"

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
		cut := strings.LastIndex(p[:MaxChild], ". ")
		if cut < MaxChild/2 {
			cut = MaxChild
		} else {
			cut += 1
		}
		out = append(out, strings.TrimSpace(p[:cut]))
		p = strings.TrimSpace(p[cut:])
	}
	if p != "" {
		out = append(out, p)
	}
	return out
}

func lastN(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// Window returns body when it fits MaxParent; otherwise the MaxParent-char
// window around the first occurrence of child, widened to paragraph
// boundaries when that does not exceed the cap.
func Window(body, child string) (string, bool) {
	if len(body) <= MaxParent {
		return body, false
	}
	at := strings.Index(body, child)
	if at < 0 {
		at = 0
	}
	start := at + len(child)/2 - MaxParent/2
	if start < 0 {
		start = 0
	}
	end := start + MaxParent
	if end > len(body) {
		end = len(body)
		start = end - MaxParent
	}
	// Snap INWARD to paragraph boundaries so the window never exceeds MaxParent:
	// move start forward to the next "\n\n" after it (if that keeps the child
	// inside), and end backward to the last "\n\n" before it.
	if i := strings.Index(body[start:end], "\n\n"); i >= 0 && start+i+2 <= at {
		start += i + 2
	}
	if j := strings.LastIndex(body[start:end], "\n\n"); j >= 0 && start+j >= at+len(child) {
		end = start + j
	}
	return body[start:end], true
}
