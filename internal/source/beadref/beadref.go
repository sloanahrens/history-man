// Package beadref finds bead ids named in free text (commit messages,
// review notes). An id counts only when its prefix is a known tracker's,
// which is what keeps words like "read-only" out.
package beadref

import "regexp"

var re = regexp.MustCompile(`\b([a-z]{2,10})-[a-z0-9]{2,8}(\.[0-9]+)?\b`)

// IDs returns the distinct bead ids in text whose prefix is in prefixes,
// in order of first appearance.
func IDs(text string, prefixes map[string]bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		if prefixes[m[1]] && !seen[m[0]] {
			seen[m[0]] = true
			out = append(out, m[0])
		}
	}
	return out
}

// Set turns a prefix list into the lookup IDs takes.
func Set(prefixes []string) map[string]bool {
	s := make(map[string]bool, len(prefixes))
	for _, p := range prefixes {
		s[p] = true
	}
	return s
}
