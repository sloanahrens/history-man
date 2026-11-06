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
	// BinaryRule is a tracked file with a NUL byte. It is excused by path only,
	// because its content is never scanned for a word.
	BinaryRule = "binary file"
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

// Allow excuses one rule in one file. For the line rules, Line is the SHA-256
// of the exact line's content and excuses that line and no other. For
// BinaryRule the entry is path-scoped (Line is empty): a binary's content is
// never scanned, so there is no line to name. An empty path or reason is
// refused: an empty path would excuse the rule everywhere.
type Allow struct {
	Path   string
	Rule   string
	Line   string
	Reason string
}

// DefaultRules returns the shape rules that apply to every line: a home
// directory that names a person, and an email address outside the exempt
// shapes (a reserved documentation domain, the town's identity domain, or the
// git scp-remote shape).
func DefaultRules() []Rule {
	return []Rule{
		{Name: HomePathRule, Find: hasHomePath},
		{Name: EmailRule, Find: hasRealEmail},
	}
}

// HashWord returns the lower-case SHA-256 hex digest of word.
func HashWord(word string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(word)))
	return hex.EncodeToString(sum[:])
}

// hashLine returns the SHA-256 hex digest of a line's exact content, the form
// an Allow entry uses.
func hashLine(line string) string {
	sum := sha256.Sum256([]byte(line))
	return hex.EncodeToString(sum[:])
}

// sha256Hex matches one digest as blocked.sha256 and allow.tsv write it.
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

// LoadAllow reads the line-scoped allowlist: one tab-separated entry per line,
// path, rule, line digest and reason, with blank lines and "#" comments
// ignored. The digest field is empty only for a BinaryRule entry. A line with
// another field count is an error, and the error never repeats its content.
func LoadAllow(fsys fs.FS, name string) ([]Allow, error) {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, fmt.Errorf("hygiene: read allowlist: %w", err)
	}
	var allow []Allow
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			return nil, fmt.Errorf("hygiene: %s line %d: want four tab-separated fields", name, i+1)
		}
		allow = append(allow, Allow{
			Path:   strings.TrimSpace(fields[0]),
			Rule:   strings.TrimSpace(fields[1]),
			Line:   strings.TrimSpace(fields[2]),
			Reason: strings.TrimSpace(fields[3]),
		})
	}
	return allow, nil
}

// Scan reports every line of every path that carries a blocked word or
// matches a shape rule, except for what allow excuses and what the GitHub
// handle excuse covers. A path whose name carries a blocked word is one finding
// of its own, with no excuse. A tracked binary is a finding of its own and its
// bytes are never scanned. Paths are the files to read from fsys; a read error
// is returned, never read as a clean file.
func Scan(fsys fs.FS, paths []string, rules []Rule, blocked map[string]bool, allow []Allow) ([]Finding, error) {
	if len(blocked) == 0 {
		return nil, errors.New("hygiene: blocked word set is empty")
	}
	for _, r := range rules {
		if r.Find == nil {
			return nil, fmt.Errorf("hygiene: rule %q has no matcher", r.Name)
		}
	}
	// known memoises the digest test for each word of this scan; the blocked
	// set cannot change while the scan runs.
	known := map[string]bool{}
	var out []Finding
	seen := map[Finding]bool{}
	add := func(f Finding) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	for _, path := range paths {
		// A blocked word in the name is a finding whatever the content holds, so
		// a file named after the operator is refused even when its bytes are
		// clean. One finding per path, whole-file like the binary finding. No
		// excuse applies: the GitHub handle and the allowlist do not cover a
		// name, and renaming the file is the only fix.
		if len(blockedWords(path, blocked, known)) > 0 {
			add(Finding{Path: path, Line: 1, Rule: BlockedWordRule})
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return nil, fmt.Errorf("hygiene: read %s: %w", path, err)
		}
		if bytes.IndexByte(data, 0) >= 0 {
			if !binaryExcused(path, allow) {
				add(Finding{Path: path, Line: 1, Rule: BinaryRule})
			}
			continue
		}
		for i, line := range strings.Split(string(data), "\n") {
			n := i + 1
			for _, r := range rules {
				if r.Find(line) {
					f := Finding{Path: path, Line: n, Rule: r.Name}
					if !lineExcused(f, line, allow) {
						add(f)
					}
				}
			}
			for _, word := range blockedWords(line, blocked, known) {
				if isGitHubHandle(word, line) {
					continue
				}
				f := Finding{Path: path, Line: n, Rule: BlockedWordRule, word: word}
				if !lineExcused(f, line, allow) {
					add(f)
				}
			}
		}
	}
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

// lineExcused reports whether an allow entry names this finding's path and
// rule and the digest of the line it sits on.
func lineExcused(f Finding, line string, allow []Allow) bool {
	for _, e := range allow {
		if e.Rule == f.Rule && underPath(f.Path, e.Path) && e.Line == hashLine(line) {
			return true
		}
	}
	return false
}

// binaryExcused reports whether an allow entry names this binary file by path.
func binaryExcused(path string, allow []Allow) bool {
	for _, e := range allow {
		if e.Rule == BinaryRule && underPath(path, e.Path) {
			return true
		}
	}
	return false
}

// ValidateAllow refuses every entry that cannot do its job: it names no path,
// rule or reason; it is file-scoped for a line rule; its digest is malformed;
// it names no tracked file, line or binary; or its rule does not fire on the
// line its digest names. A stale entry hides the next occurrence of what the
// rule exists to catch. blocked is the digest set the blocked-word rule is
// judged against; an entry naming that rule is refused when the set is empty,
// because the check cannot then show the rule fires.
func ValidateAllow(allow []Allow, fsys fs.FS, paths []string, blocked map[string]bool) error {
	lines, binaries, err := treeIndex(fsys, paths)
	if err != nil {
		return err
	}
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
			if e.Rule == BinaryRule {
				why = append(why, checkBinaryEntry(e, paths, binaries)...)
			} else {
				why = append(why, checkLineEntry(e, paths, lines, blocked)...)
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

// checkBinaryEntry returns the reasons a binary allow entry cannot do its job.
func checkBinaryEntry(e Allow, paths []string, binaries map[string]bool) []string {
	if e.Line != "" {
		return []string{"is line-scoped, but a binary file is excused by path only"}
	}
	named := false
	for p := range binaries {
		if underPath(p, e.Path) {
			named = true
			break
		}
	}
	if named {
		return nil
	}
	if anyPath(paths, e.Path) {
		return []string{"names no tracked binary file"}
	}
	return []string{"names no tracked file"}
}

// checkLineEntry returns the reasons a line allow entry cannot do its job.
func checkLineEntry(e Allow, paths []string, lines map[string]map[string]string, blocked map[string]bool) []string {
	var why []string
	if e.Line == "" {
		why = append(why, "is file-scoped, but this rule is excused by one line digest only")
	} else if !sha256Hex.MatchString(strings.ToLower(e.Line)) {
		why = append(why, "does not hold a SHA-256 line digest")
	}
	if len(why) > 0 {
		return why
	}
	named := false
	for p, byDigest := range lines {
		if underPath(p, e.Path) {
			named = true
			if text, ok := byDigest[e.Line]; ok {
				return ruleFiresOn(e.Rule, text, blocked)
			}
		}
	}
	if !named && !anyPath(paths, e.Path) {
		return []string{"names no tracked file"}
	}
	return []string{"matches no tracked line"}
}

// ruleFiresOn returns the reason the named rule does not fire on line. A row
// that names a line its rule does not match is stale: it hides nothing now, and
// it would hide the next real occurrence of that rule on the line. The
// blocked-word rule fires when a blocked word on the line is not the GitHub
// handle the scan excuses, exactly as Scan builds that finding. A rule this
// check has no matcher for cannot be shown to fire, and unknown is refused.
func ruleFiresOn(name, line string, blocked map[string]bool) []string {
	for _, r := range DefaultRules() {
		if r.Name == name {
			if r.Find(line) {
				return nil
			}
			return []string{"names a line its rule does not match"}
		}
	}
	if name == BlockedWordRule {
		if len(blocked) == 0 {
			return []string{"names the blocked-word rule, but the check has no blocked word set"}
		}
		for _, word := range blockedWords(line, blocked, map[string]bool{}) {
			if !isGitHubHandle(word, line) {
				return nil
			}
		}
		return []string{"names a line its rule does not match"}
	}
	return []string{fmt.Sprintf("names rule %q, which this check cannot evaluate on a line", name)}
}

// anyPath reports whether any tracked path falls under prefix.
func anyPath(paths []string, prefix string) bool {
	for _, p := range paths {
		if underPath(p, prefix) {
			return true
		}
	}
	return false
}

// treeIndex reads every path and returns, per file, the text of each line keyed
// by its digest, and the set of files that are binary. A read error is
// returned, never read as an empty file.
func treeIndex(fsys fs.FS, paths []string) (map[string]map[string]string, map[string]bool, error) {
	lines := map[string]map[string]string{}
	binaries := map[string]bool{}
	for _, path := range paths {
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return nil, nil, fmt.Errorf("hygiene: read %s: %w", path, err)
		}
		if bytes.IndexByte(data, 0) >= 0 {
			binaries[path] = true
			continue
		}
		set := map[string]string{}
		for _, line := range strings.Split(string(data), "\n") {
			set[hashLine(line)] = line
		}
		lines[path] = set
	}
	return lines, binaries, nil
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

// wordPattern is a word: a maximal run of Unicode letters and digits. Every
// other character, underscore and hyphen included, separates words, so a path
// segment and a hyphenated ticket carry a blocked word, while a letter or
// digit written directly before or after it does not.
var wordPattern = regexp.MustCompile(`[\p{L}\p{Nd}]+`)

// blockedWords returns the lower-case words on text, a line or a path, whose
// digest is in blocked.
func blockedWords(text string, blocked map[string]bool, known map[string]bool) []string {
	var out []string
	for _, w := range wordPattern.FindAllString(text, -1) {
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

// emailAddress matches an email-shaped token. The last label is two or more
// letters, so a one-letter label, an IP address and a version number are not
// addresses, and a reserved domain followed by more letters is judged as the
// longer domain rather than as the reserved one.
var emailAddress = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

// reservedDomains are the documentation domains the email rule leaves alone.
// Each is matched whole-label-wise: the domain itself and its subdomains, never
// a longer name that merely ends in its labels.
var reservedDomains = []string{"example.com", "example.org", "example.net"}

// agentDomain is the town's internal identity domain; an agent's address is not
// a person's.
const agentDomain = "gastown.local"

// exemptDomain reports whether the email rule leaves domain alone: a reserved
// documentation domain or the town's identity domain matched whole-label-wise,
// or a reserved last label that names no real top-level domain.
func exemptDomain(domain string) bool {
	domain = strings.ToLower(domain)
	for _, reserved := range reservedDomains {
		if domain == reserved || strings.HasSuffix(domain, "."+reserved) {
			return true
		}
	}
	if domain == agentDomain || strings.HasSuffix(domain, "."+agentDomain) {
		return true
	}
	last := domain[strings.LastIndexByte(domain, '.')+1:]
	return last == "invalid" || last == "example" || last == "test" || last == "localhost"
}

// scpRemote reports whether the address ending at end is the git scp-remote
// shape: the user is exactly "git" and a path character comes right after the
// colon. Any other colon after an address is prose, and the address is judged
// by its domain.
func scpRemote(text, line string, end int) bool {
	at := strings.LastIndexByte(text, '@')
	if at < 0 || text[:at] != "git" {
		return false
	}
	return end+1 < len(line) && line[end] == ':' && isPathStart(line[end+1])
}

// isPathStart reports whether b can begin the path of an scp-style remote.
func isPathStart(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	return strings.ContainsRune("._~-+/", rune(b))
}

// hasRealEmail reports whether line carries an address outside the exempt
// shapes: a reserved documentation domain, the town's identity domain, or the
// git scp-remote shape. A colon after an address does not excuse it.
func hasRealEmail(line string) bool {
	for _, m := range emailAddress.FindAllStringIndex(line, -1) {
		text := line[m[0]:m[1]]
		if scpRemote(text, line, m[1]) {
			continue
		}
		domain := text[strings.LastIndexByte(text, '@')+1:]
		if exemptDomain(domain) {
			continue
		}
		return true
	}
	return false
}
