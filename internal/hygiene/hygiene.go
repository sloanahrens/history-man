// Package hygiene keeps the operator's personal details out of the repository.
//
// The words that count as personal are held only as SHA-256 digests in
// blocked.sha256, so the checkout carries no copy of them. A finding names the
// file, the line and the rule, and never the matched text: a report that
// repeated a name would leak it again.
package hygiene

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
)

// Rule names that a finding can carry.
const (
	BlockedWordRule = "blocked-word"
	HomePathRule    = "home-path"
	EmailRule       = "email"
)

// Rule is one named check over a line. Find reports whether the line carries
// what the rule refuses.
type Rule struct {
	Name string
	Find func(line string) bool
}

// Finding names one line that carries something the tree may not carry.
type Finding struct {
	Path string
	Line int
	Rule string

	// word is the lower-case blocked word of a BlockedWordRule finding. It is
	// unexported so that no caller can print the text the scan exists to keep
	// out of the tree.
	word string
}

// String names the finding without repeating the matched text.
func (f Finding) String() string {
	return fmt.Sprintf("%s:%d: %s", f.Path, f.Line, f.Rule)
}

// Allow excuses one rule in one file or one directory tree. Path is a file
// name or a directory prefix ending in "/". A reason is required: an excuse
// without one is how a rule quietly stops working.
type Allow struct {
	Path   string
	Rule   string
	Reason string
}

// DefaultRules returns the shape rules that apply to every line: a home
// directory that names a person, and an email address that is not one of the
// reserved documentation domains.
func DefaultRules() []Rule {
	return []Rule{
		{Name: HomePathRule, Find: hasHomePath},
		{Name: EmailRule, Find: hasRealEmail},
	}
}

// DefaultAllow excuses the one tracked file where a home path is the subject
// under test: the scrubber's tests plant invented user names as input and as
// expected output.
func DefaultAllow() []Allow {
	return []Allow{{
		Path:   "internal/provider/jev/scrub_test.go",
		Rule:   HomePathRule,
		Reason: "the scrubber's tests plant invented home-directory paths as input and expected output",
	}}
}

// HashWord returns the lower-case SHA-256 hex digest of word.
func HashWord(word string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(word)))
	return hex.EncodeToString(sum[:])
}

// sha256Hex matches one digest as blocked.sha256 writes it.
var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// LoadBlocked reads a file of SHA-256 digests, one per line, ignoring blank
// lines and "#" comments. A missing file, a file that holds no digest, and a
// line that is not a digest are all errors: a scan over an empty set would
// pass every tree.
func LoadBlocked(fsys fs.FS, name string) (map[string]bool, error) {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, fmt.Errorf("hygiene: read blocked words: %w", err)
	}
	blocked := map[string]bool{}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !sha256Hex.MatchString(strings.ToLower(line)) {
			// The line may hold the very word this file exists to hide, so the
			// error names the line number and never its content.
			return nil, fmt.Errorf("hygiene: %s line %d is not a SHA-256 digest", name, i+1)
		}
		blocked[strings.ToLower(line)] = true
	}
	if len(blocked) == 0 {
		return nil, fmt.Errorf("hygiene: %s holds no digests", name)
	}
	return blocked, nil
}

// Scan reports every line of every path that carries a blocked word or
// matches a shape rule, except for what allow excuses and what the GitHub
// handle excuse covers. Paths are the files to read from fsys; a read error is
// returned, never read as a clean file.
func Scan(fsys fs.FS, paths []string, rules []Rule, blocked map[string]bool, allow []Allow) ([]Finding, error) {
	if len(blocked) == 0 {
		return nil, errors.New("hygiene: blocked word set is empty")
	}
	for _, r := range rules {
		if r.Find == nil {
			return nil, fmt.Errorf("hygiene: rule %q has no matcher", r.Name)
		}
	}
	// known memoises the digest test for each token of this scan; the blocked
	// set cannot change while the scan runs.
	known := map[string]bool{}
	var out []Finding
	seen := map[Finding]bool{}
	for _, path := range paths {
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return nil, fmt.Errorf("hygiene: read %s: %w", path, err)
		}
		if bytes.IndexByte(data, 0) >= 0 {
			continue // binary, not text
		}
		for i, line := range strings.Split(string(data), "\n") {
			n := i + 1
			for _, r := range rules {
				if r.Find(line) {
					f := Finding{Path: path, Line: n, Rule: r.Name}
					if !seen[f] {
						seen[f] = true
						out = append(out, f)
					}
				}
			}
			for _, word := range blockedWords(line, blocked, known) {
				if isGitHubHandle(word, line) {
					continue
				}
				f := Finding{Path: path, Line: n, Rule: BlockedWordRule, word: word}
				if !seen[f] {
					seen[f] = true
					out = append(out, f)
				}
			}
		}
	}
	out = unexcused(out, allow)
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		return a.word < b.word
	})
	return out, nil
}

// unexcused drops the findings an allowlist entry covers.
func unexcused(findings []Finding, allow []Allow) []Finding {
	if len(allow) == 0 {
		return findings
	}
	var out []Finding
	for _, f := range findings {
		excused := false
		for _, e := range allow {
			if e.Rule == f.Rule && underPath(f.Path, e.Path) {
				excused = true
				break
			}
		}
		if !excused {
			out = append(out, f)
		}
	}
	return out
}

// ValidateAllow fails when an entry cannot do its job: it names no path, rule
// or reason, or it matches no file in paths. A stale entry hides the next
// occurrence of a name in the file it used to cover.
func ValidateAllow(allow []Allow, paths []string) error {
	var problems []string
	for i, e := range allow {
		var why []string
		if strings.TrimSpace(e.Path) == "" {
			why = append(why, "has no path")
		}
		if strings.TrimSpace(e.Rule) == "" {
			why = append(why, "has no rule")
		}
		if strings.TrimSpace(e.Reason) == "" {
			why = append(why, "has no reason")
		}
		if len(why) == 0 {
			matched := false
			for _, p := range paths {
				if underPath(p, e.Path) {
					matched = true
					break
				}
			}
			if !matched {
				why = append(why, "excuses no tracked file")
			}
		}
		if len(why) > 0 {
			problems = append(problems, fmt.Sprintf("hygiene: allowlist entry %d (%q, %q) %s", i, e.Path, e.Rule, strings.Join(why, " and ")))
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// underPath reports whether path is the entry's file or sits under its
// directory prefix. A bare prefix does not match a longer file name, so
// "go.mod" never excuses "go.mod.bak".
func underPath(path, prefix string) bool {
	if prefix == "" {
		return false
	}
	return path == prefix || (strings.HasSuffix(prefix, "/") && strings.HasPrefix(path, prefix))
}

// wordPattern is a whole word: a run of letters, digits and underscores. A
// token is tested as a whole, so a longer word that merely contains a blocked
// word is not a finding.
var wordPattern = regexp.MustCompile(`[A-Za-z0-9_]+`)

// blockedWords returns the lower-case words on line whose digest is in
// blocked.
func blockedWords(line string, blocked map[string]bool, known map[string]bool) []string {
	var out []string
	for _, w := range wordPattern.FindAllString(line, -1) {
		lower := strings.ToLower(w)
		isBlocked, ok := known[lower]
		if !ok {
			isBlocked = blocked[HashWord(lower)]
			known[lower] = isBlocked
		}
		if isBlocked {
			out = append(out, lower)
		}
	}
	return out
}

// githubAccount matches the account segment of a GitHub URL, in both the
// https and the git scp forms.
var githubAccount = regexp.MustCompile(`(?i)(?:github\.com/|git@github\.com:)([A-Za-z0-9._-]+)`)

// isGitHubHandle is the one line-level excuse. It exists because the module
// path is the operator's GitHub account, and renaming the module is a separate
// decision. On a line that holds a GitHub URL the account word is excused, and
// only that word: a name, an email address or a home path on the same line is
// still a finding.
func isGitHubHandle(word, line string) bool {
	for _, m := range githubAccount.FindAllStringSubmatch(line, -1) {
		if strings.EqualFold(m[1], word) {
			return true
		}
	}
	return false
}

// homePath matches a home directory that starts at a boundary and runs to the
// next delimiter, the way the scrubber reads one. The boundary keeps a URL's
// /home/ segment from counting, and the name may be non-ASCII.
var homePath = regexp.MustCompile(`(?:^|[^A-Za-z0-9._~%-])/(?:Users|home)/[^/\s"'<>` + "`" + `\[\](){};,]+`)

// hasHomePath reports whether line carries a home directory that names a
// person.
func hasHomePath(line string) bool {
	return homePath.MatchString(line)
}

// emailAddress matches an email-shaped string.
var emailAddress = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

// hasRealEmail reports whether line carries an address that is not in one of
// the reserved documentation domains and is not a git scp-style remote
// (git@github.com:owner/repo).
func hasRealEmail(line string) bool {
	for _, m := range emailAddress.FindAllStringIndex(line, -1) {
		if m[1] < len(line) && line[m[1]] == ':' {
			continue
		}
		text := line[m[0]:m[1]]
		at := strings.LastIndexByte(text, '@')
		domain := strings.ToLower(text[at+1:])
		if strings.HasPrefix(domain, "example.") || strings.HasSuffix(domain, ".test") || strings.HasSuffix(domain, ".invalid") {
			continue
		}
		return true
	}
	return false
}
