package hygiene

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

// The blocked words are built from pieces so that this file, which the tree
// scan also reads, carries no plaintext name.
const (
	namePiece   = "sl" + "oan"
	otherPiece  = "ah" + "rens"
	handlePiece = namePiece + otherPiece
)

// mustBlocked loads the package's real digest file: the scan's idea of a
// blocked word and the file's digests are tested together.
func mustBlocked(t *testing.T) map[string]bool {
	t.Helper()
	blocked, err := LoadBlocked(os.DirFS("."), "blocked.sha256")
	if err != nil {
		t.Fatalf("load blocked words: %v", err)
	}
	return blocked
}

// planted joins the pieces of an address, so no source line of this test file
// forms one that the tree scan would report.
func planted(local, domain string) string {
	return local + "@" + domain
}

// scanText runs the production scan over one in-memory file.
func scanText(t *testing.T, text string, blocked map[string]bool) []Finding {
	t.Helper()
	fsys := fstest.MapFS{"notes.txt": &fstest.MapFile{Data: []byte(text)}}
	got, err := Scan(fsys, []string{"notes.txt"}, DefaultRules(), blocked, nil)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return got
}

// TestScanReportsFindings drives the failing branch through its own test: a
// planted blocked word, a planted home path, a planted email and a planted
// tracked binary yield one finding each, each naming the file and line and
// none repeating the matched text.
func TestScanReportsFindings(t *testing.T) {
	home := "/Us" + "ers/" + "someone"
	email := "someone" + "@" + "corp" + ".com"
	fsys := fstest.MapFS{
		"notes.txt": &fstest.MapFile{Data: []byte("author " + namePiece + "\n" +
			"see " + home + "\n" +
			"mail " + email + "\n")},
		"logo.bin": &fstest.MapFile{Data: []byte("image\x00" + namePiece + "\n")},
	}
	got, err := Scan(fsys, []string{"notes.txt", "logo.bin"}, DefaultRules(), mustBlocked(t), nil)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}

	want := []Finding{
		{Path: "logo.bin", Line: 1, Rule: BinaryRule},
		{Path: "notes.txt", Line: 1, Rule: BlockedWordRule},
		{Path: "notes.txt", Line: 2, Rule: HomePathRule},
		{Path: "notes.txt", Line: 3, Rule: EmailRule},
	}
	if len(got) != len(want) {
		t.Fatalf("findings %v; want %v", got, want)
	}
	for i := range want {
		if got[i].Path != want[i].Path || got[i].Line != want[i].Line || got[i].Rule != want[i].Rule {
			t.Errorf("finding %d = %s; want %s", i, got[i], want[i])
		}
	}
	for _, f := range got {
		report := f.String()
		for _, text := range []string{namePiece, home, email} {
			if strings.Contains(report, text) {
				t.Errorf("report %q repeats the matched text %q", report, text)
			}
		}
	}
}

// TestTrackedBinaryIsAFinding holds the binary rule: a tracked file with a NUL
// byte is a finding unless an entry excuses its path, and its content is never
// hash-scanned. Binaries are allowlisted by path only, because there is no
// line to name.
func TestTrackedBinaryIsAFinding(t *testing.T) {
	fsys := fstest.MapFS{
		"logo.bin": &fstest.MapFile{Data: []byte("image\x00" + namePiece)},
	}
	got, err := Scan(fsys, []string{"logo.bin"}, DefaultRules(), mustBlocked(t), nil)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(got) != 1 || got[0].Rule != BinaryRule || got[0].Line != 1 {
		t.Fatalf("findings %v; want one %s finding on line 1", got, BinaryRule)
	}

	allow := []Allow{{Path: "logo.bin", Rule: BinaryRule, Reason: "the test image is a PNG"}}
	got, err = Scan(fsys, []string{"logo.bin"}, DefaultRules(), mustBlocked(t), allow)
	if err != nil {
		t.Fatalf("scan with an allow entry: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("findings %v; want none for an allowlisted binary", got)
	}
}

// TestBlockedWordsWholeWord holds the scan to the word rule: a word is a run of
// letters and digits, so a longer word that contains a blocked word is not a
// finding while the word itself is, whatever separates it.
func TestBlockedWordsWholeWord(t *testing.T) {
	blocked := mustBlocked(t)
	for _, tc := range []struct {
		name string
		line string
		want int
	}{
		{"bare word", "author " + namePiece, 1},
		{"trailing letter", "author " + namePiece + "s", 0},
		{"trailing digit and letter", "author " + namePiece + "2x", 0},
		{"leading letter", "author x" + namePiece, 0},
		{"hyphen separates", "ticket " + namePiece + "-7fc", 1},
		{"underscore separates both words", namePiece + "_" + otherPiece, 2},
		{"punctuation around", "(" + namePiece + ")", 1},
		{"path segment", "crew/" + namePiece, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := scanText(t, tc.line+"\n", blocked)
			n := 0
			for _, f := range got {
				if f.Rule == BlockedWordRule {
					n++
				}
			}
			if n != tc.want {
				t.Fatalf("blocked-word findings on %q = %d; want %d", tc.line, n, tc.want)
			}
		})
	}
}

// TestLineExcuseCoversOnlyTheHandle proves the GitHub line excuse is narrow: it
// covers the account word of a GitHub URL and nothing else on that line, so a
// name, an email address or a home path on the same line is still a finding.
func TestLineExcuseCoversOnlyTheHandle(t *testing.T) {
	email := "someone" + "@" + "corp" + ".com"
	home := "/Us" + "ers/" + "someone"
	text := strings.Join([]string{
		`import "github.com/` + handlePiece + `"`,
		"URL " + planted("git", "github.com") + ":" + handlePiece + "/history-man",
		`// github.com/` + handlePiece + ` written by ` + namePiece,
		`// github.com/` + handlePiece + ` mail ` + email,
		`// github.com/` + handlePiece + ` home ` + home,
	}, "\n") + "\n"
	got := scanText(t, text, mustBlocked(t))

	want := map[int]string{3: BlockedWordRule, 4: EmailRule, 5: HomePathRule}
	byLine := map[int][]Finding{}
	for _, f := range got {
		byLine[f.Line] = append(byLine[f.Line], f)
	}
	for line := 1; line <= 5; line++ {
		wantRule, ok := want[line]
		if !ok {
			if len(byLine[line]) != 0 {
				t.Errorf("line %d = %v; want no finding", line, byLine[line])
			}
			continue
		}
		if len(byLine[line]) != 1 || byLine[line][0].Rule != wantRule {
			t.Errorf("line %d = %v; want one %s finding", line, byLine[line], wantRule)
		}
	}
}

// TestAnAddressFollowedByAColonInProseIsAFinding holds the email rule to its
// exact exemptions through the production scan. A reserved documentation
// domain is matched whole-label-wise, a reserved last label is exempt whole,
// the town's identity domain is exempt with its subdomains, and a colon after
// an address excuses only the git scp-remote shape. Every lookalike is a
// finding, and a label too short to be a domain makes no address at all.
func TestAnAddressFollowedByAColonInProseIsAFinding(t *testing.T) {
	blocked := mustBlocked(t)
	for _, tc := range []struct {
		name string
		line string
		want int
	}{
		{"reserved com domain", "write to " + planted("a", "example.com"), 0},
		{"reserved org domain", "write to " + planted("a", "example.org"), 0},
		{"reserved net domain", "write to " + planted("a", "example.net"), 0},
		{"reserved subdomain", "write to " + planted("a", "x.example.com"), 0},
		{"test domain", "write to " + planted("a", "x.test"), 0},
		{"invalid domain", "write to " + planted("a", "x.invalid"), 0},
		{"town identity", "write to " + planted("a", "gastown.local"), 0},
		{"town subdomain", "write to " + planted("a", "x.gastown.local"), 0},
		{"scp remote", "clone " + planted("git", "github.com") + ":owner/repo.git", 0},
		{"scp remote with an absolute path", "clone " + planted("git", "github.com") + ":/srv/repo.git", 0},
		{"numeric last label is not an address", "connect " + planted("user:password", "127.0.0.1"), 0},
		{"address before a colon in prose", "write to " + planted("writer", "acme.io") + ": ask for access", 1},
		{"scp remote with a space after the colon", "see " + planted("git", "github.com") + ": next", 1},
		{"scp remote with nothing after the colon", "clone " + planted("git", "github.com") + ":", 1},
		{"scp-looking path without the colon", "see " + planted("git", "github.com") + "/owner/repo", 1},
		{"scp remote with the wrong user", "clone " + planted("writer", "github.com") + ":owner/repo.git", 1},
		{"user ending in git", "clone " + planted("xgit", "github.com") + ":owner/repo.git", 1},
		{"user starting with git", "clone " + planted("gitx", "github.com") + ":owner/repo.git", 1},
		{"example last label", "write to " + planted("a", "x.example"), 0},
		{"example last label in a bare name", "the host.example machine", 0},
		{"example last label under a host", "write to " + planted("a", "x.host.example"), 0},
		{"reserved name inside a longer domain", "write to " + planted("a", "notexample.com"), 1},
		{"reserved domain with a suffix label", "write to " + planted("a", "example.com.evil.io"), 1},
		{"reserved domain behind a subdomain", "write to " + planted("a", "host.example.com.evil.io"), 1},
		{"reserved domain with a hyphenated label", "write to " + planted("a", "example.com-x.io"), 1},
		{"example label with another tld", "write to " + planted("a", "example.evil.io"), 1},
		{"reserved label not last", "write to " + planted("a", "x.invalid.io"), 1},
		{"reserved label as a substring", "write to " + planted("a", "testing.io"), 1},
		{"town domain with a suffix label", "write to " + planted("a", "gastown.local.evil.io"), 1},
		{"reserved domain with a trailing label character", "write to " + planted("a", "example.comx"), 1},
		{"one-letter last label is not an address", "write to " + planted("a", "b.c"), 0},
		{"numeric last label after a letter is not an address", "write to " + planted("a", "x.1"), 0},
		{"single-letter uppercase last label", "see " + planted("x", "pkg.F") + " in the census", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			for _, f := range scanText(t, tc.line+"\n", blocked) {
				if f.Rule == EmailRule {
					n++
				}
			}
			if n != tc.want {
				t.Fatalf("email findings on %q = %d; want %d", tc.line, n, tc.want)
			}
		})
	}
}

// TestAllowlistIsValid drives the refusal branches of the allowlist check and
// confirms the usable entries are accepted. An entry with no path, rule or
// reason, a file-scoped excuse for a line rule, a malformed digest, a stale
// line digest and a path that names no tracked file or binary all fail.
func TestAllowlistIsValid(t *testing.T) {
	line := "the fixture sees /Us" + "ers/someone"
	fsys := fstest.MapFS{
		"notes.txt": &fstest.MapFile{Data: []byte(line + "\n")},
		"logo.bin":  &fstest.MapFile{Data: []byte("image\x00")},
	}
	paths := []string{"notes.txt", "logo.bin"}
	for _, tc := range []struct {
		name  string
		allow []Allow
		want  string
	}{
		{"empty path", []Allow{{"", BlockedWordRule, hashLine(line), "why"}}, "has no path"},
		{"empty rule", []Allow{{"notes.txt", "", hashLine(line), "why"}}, "has no rule"},
		{"empty reason", []Allow{{"notes.txt", BlockedWordRule, hashLine(line), ""}}, "has no reason"},
		{"file-scoped blocked word", []Allow{{"notes.txt", BlockedWordRule, "", "why"}}, "file-scoped"},
		{"file-scoped home path", []Allow{{"notes.txt", HomePathRule, "", "why"}}, "file-scoped"},
		{"malformed digest", []Allow{{"notes.txt", BlockedWordRule, "deadbeef", "why"}}, "does not hold a SHA-256 line digest"},
		{"stale line digest", []Allow{{"notes.txt", BlockedWordRule, strings.Repeat("a", 64), "why"}}, "matches no tracked line"},
		{"names no tracked file", []Allow{{"gone.txt", BlockedWordRule, hashLine(line), "why"}}, "names no tracked file"},
		{"binary entry with a line", []Allow{{"logo.bin", BinaryRule, hashLine(line), "why"}}, "is line-scoped"},
		{"binary entry for a text file", []Allow{{"notes.txt", BinaryRule, "", "why"}}, "names no tracked binary file"},
		{"valid line entry", []Allow{{"notes.txt", HomePathRule, hashLine(line), "why"}}, ""},
		{"valid binary entry", []Allow{{"logo.bin", BinaryRule, "", "why"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAllow(tc.allow, fsys, paths, mustBlocked(t))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("validate: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v; want %q", err, tc.want)
			}
		})
	}
}

// TestAStaleRowForAFixedLineIsRefusedEvenWhenTheLineIsStillThere holds the
// allowlist to the staleness rule: a row whose rule does not fire on the line
// its digest names is refused, even though the line is still tracked and its
// digest still matches. The same row is accepted when the rule does fire,
// including the blocked-word rule, and a rule this check has no matcher for is
// refused rather than trusted.
func TestAStaleRowForAFixedLineIsRefusedEvenWhenTheLineIsStillThere(t *testing.T) {
	withEmail := "mail " + planted("someone", "corp.com")
	withoutEmail := "the address was removed from this line"
	withHome := "see /Us" + "ers/someone"
	withoutHome := "the home path was removed from this line"
	withWord := "author " + namePiece
	fsys := fstest.MapFS{
		"notes.txt": &fstest.MapFile{Data: []byte(strings.Join([]string{
			withEmail, withoutEmail, withHome, withoutHome, withWord,
		}, "\n") + "\n")},
	}
	paths := []string{"notes.txt"}
	for _, tc := range []struct {
		name  string
		allow Allow
		want  string
	}{
		{"email row on a line without an address", Allow{"notes.txt", EmailRule, hashLine(withoutEmail), "why"}, "its rule does not match"},
		{"home path row without a home path", Allow{"notes.txt", HomePathRule, hashLine(withoutHome), "why"}, "its rule does not match"},
		{"blocked word row on a line without the word", Allow{"notes.txt", BlockedWordRule, hashLine(withEmail), "why"}, "its rule does not match"},
		{"rule this check cannot evaluate", Allow{"notes.txt", "no-such-rule", hashLine(withWord), "why"}, "cannot evaluate"},
		{"email row on a line with an address", Allow{"notes.txt", EmailRule, hashLine(withEmail), "why"}, ""},
		{"home path row on a line with a home path", Allow{"notes.txt", HomePathRule, hashLine(withHome), "why"}, ""},
		{"blocked word row on a line with the word", Allow{"notes.txt", BlockedWordRule, hashLine(withWord), "why"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAllow([]Allow{tc.allow}, fsys, paths, mustBlocked(t))
			if tc.want == "" {
				if err != nil {
					t.Fatalf("validate: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v; want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "matches no tracked line") {
				t.Fatalf("error %q refuses the digest, not the rule; the line is still there", err)
			}
		})
	}
	// A blocked-word row cannot be judged without the digest set, so the check
	// refuses it rather than trusting it.
	t.Run("blocked word row without a blocked set", func(t *testing.T) {
		err := ValidateAllow([]Allow{{"notes.txt", BlockedWordRule, hashLine(withWord), "why"}}, fsys, paths, nil)
		if err == nil || !strings.Contains(err.Error(), "has no blocked word set") {
			t.Fatalf("error %v; want the empty blocked set refused", err)
		}
	})
}

// TestAllowedBlockedWordRowStillClearsItsFinding holds the excuse path open for
// the blocked-word rule: a row naming the digest of a line that carries the
// word clears that line's finding and leaves the other line's, while a row
// whose digest names no tracked line, or whose reason is empty, is refused.
func TestAllowedBlockedWordRowStillClearsItsFinding(t *testing.T) {
	blocked := mustBlocked(t)
	excused := "author " + namePiece
	other := "reviewer " + namePiece
	fsys := fstest.MapFS{
		"notes.txt": &fstest.MapFile{Data: []byte(excused + "\n" + other + "\n")},
	}
	paths := []string{"notes.txt"}
	row := Allow{Path: "notes.txt", Rule: BlockedWordRule, Line: hashLine(excused), Reason: "the fixture plants the word"}

	got, err := Scan(fsys, paths, DefaultRules(), blocked, []Allow{row})
	if err != nil {
		t.Fatalf("scan with the row: %v", err)
	}
	if len(got) != 1 || got[0].Line != 2 || got[0].Rule != BlockedWordRule {
		t.Fatalf("findings %v; want only the blocked word on line 2", got)
	}

	if err := ValidateAllow([]Allow{row}, fsys, paths, blocked); err != nil {
		t.Fatalf("validate the usable row: %v", err)
	}

	for _, tc := range []struct {
		name  string
		allow Allow
		want  string
	}{
		{"stale line digest", Allow{Path: "notes.txt", Rule: BlockedWordRule, Line: hashLine("the line changed"), Reason: row.Reason}, "matches no tracked line"},
		{"empty reason", Allow{Path: "notes.txt", Rule: BlockedWordRule, Line: row.Line}, "has no reason"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateAllow([]Allow{tc.allow}, fsys, paths, blocked)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v; want %q", err, tc.want)
			}
		})
	}
}

// TestLoadAllowRefusesMalformed holds the allowlist loader to failing closed:
// a missing file and a line with the wrong field count are errors, and the
// error never repeats the line's content.
func TestLoadAllowRefusesMalformed(t *testing.T) {
	bad := "only\tthree\tfields"
	good := strings.Join([]string{
		"# path\trule\tline\treason",
		"notes.txt\thome-path\t" + strings.Repeat("a", 64) + "\twhy",
	}, "\n") + "\n"
	for _, tc := range []struct {
		name string
		fsys fstest.MapFS
		want string
	}{
		{"missing", fstest.MapFS{}, "read allowlist"},
		{"wrong field count", fstest.MapFS{"allow.tsv": {Data: []byte(bad + "\n")}}, "want four tab-separated fields"},
		{"valid", fstest.MapFS{"allow.tsv": {Data: []byte(good)}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LoadAllow(tc.fsys, "allow.tsv")
			if tc.want == "" {
				if err != nil {
					t.Fatalf("load: %v", err)
				}
				if len(got) != 1 || got[0].Path != "notes.txt" {
					t.Fatalf("entries %v; want the one notes.txt entry", got)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v; want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), bad) {
				t.Fatalf("error %q repeats the file's content", err)
			}
		})
	}
}

// TestLoadBlockedRefusesBadFiles holds the loader to failing closed: a missing
// file, an empty set and a line that is not a digest are errors, and the error
// never repeats the line's content.
func TestLoadBlockedRefusesBadFiles(t *testing.T) {
	plain := "not " + "a digest"
	digest := HashWord("exampleword")
	for _, tc := range []struct {
		name string
		fsys fstest.MapFS
		want string
	}{
		{"missing", fstest.MapFS{}, "read blocked words"},
		{"empty", fstest.MapFS{"blocked.sha256": {Data: []byte("\n# only a comment\n")}}, "holds no digests"},
		{"not a digest", fstest.MapFS{"blocked.sha256": {Data: []byte(plain + "\n")}}, "is not a SHA-256 digest"},
		{"valid", fstest.MapFS{"blocked.sha256": {Data: []byte("# words\n" + digest + "\n")}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LoadBlocked(tc.fsys, "blocked.sha256")
			if tc.want == "" {
				if err != nil {
					t.Fatalf("load: %v", err)
				}
				if !got[digest] {
					t.Fatalf("digest not loaded: %v", got)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v; want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), plain) {
				t.Fatalf("error %q repeats the file's content", err)
			}
		})
	}
}

// TestScanRefusesUnusableInput holds Scan to failing closed: no blocked set,
// a rule with no matcher and an unreadable path are errors, never a clean
// result.
func TestScanRefusesUnusableInput(t *testing.T) {
	fsys := fstest.MapFS{"notes.txt": {Data: []byte("plain\n")}}
	for _, tc := range []struct {
		name    string
		paths   []string
		rules   []Rule
		blocked map[string]bool
		want    string
	}{
		{"no blocked words", []string{"notes.txt"}, DefaultRules(), nil, "blocked word set is empty"},
		{"no matcher", []string{"notes.txt"}, []Rule{{Name: "broken"}}, map[string]bool{"x": true}, "has no matcher"},
		{"unreadable path", []string{"missing.txt"}, DefaultRules(), map[string]bool{"x": true}, "read missing.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Scan(fsys, tc.paths, tc.rules, tc.blocked, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("findings %v, error %v; want %q", got, err, tc.want)
			}
		})
	}
}

// TestBlockedWordInATrackedPathIsAFinding holds the path rule: a tracked file or
// directory named after a blocked word is one finding per path, whatever its
// content holds. The report names the file and the rule, and the word appears
// only inside the path itself.
func TestBlockedWordInATrackedPathIsAFinding(t *testing.T) {
	paths := []string{
		"docs/" + namePiece + "-notes.md",
		"crew/" + namePiece + "/readme.md",
	}
	fsys := fstest.MapFS{
		paths[0]: &fstest.MapFile{Data: []byte("plain text\n")},
		paths[1]: &fstest.MapFile{Data: []byte("plain text\n")},
	}
	got, err := Scan(fsys, paths, DefaultRules(), mustBlocked(t), nil)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(got) != len(paths) {
		t.Fatalf("findings %v; want one per path", got)
	}
	byPath := map[string]int{}
	for _, f := range got {
		if f.Rule != BlockedWordRule {
			t.Errorf("finding %s has rule %q; want %s", f, f.Rule, BlockedWordRule)
		}
		byPath[f.Path]++
		if report := strings.Replace(f.String(), f.Path, "", 1); strings.Contains(report, namePiece) {
			t.Errorf("report %q repeats the matched word outside its path", f)
		}
	}
	for _, p := range paths {
		if byPath[p] != 1 {
			t.Errorf("findings for %s = %d; want 1", p, byPath[p])
		}
	}
}

// TestPathWordRuleIsWholeWord holds the path rule to the word boundary: a path
// that holds the blocked word only inside a longer run of letters and digits is
// no finding, while the bare word, hyphen-separated or as a directory segment,
// is.
func TestPathWordRuleIsWholeWord(t *testing.T) {
	blocked := mustBlocked(t)
	for _, tc := range []struct {
		name string
		path string
		want int
	}{
		{"bare file name", namePiece + ".md", 1},
		{"trailing letter", namePiece + "s.md", 0},
		{"trailing digit and letter", namePiece + "2x.md", 0},
		{"leading letter", "x" + namePiece + ".md", 0},
		{"hyphen separates", "ticket-" + namePiece + "-7fc.md", 1},
		{"directory segment", "crew/" + namePiece + "/readme.md", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsys := fstest.MapFS{tc.path: &fstest.MapFile{Data: []byte("plain text\n")}}
			got, err := Scan(fsys, []string{tc.path}, DefaultRules(), blocked, nil)
			if err != nil {
				t.Fatalf("scan: %v", err)
			}
			n := 0
			for _, f := range got {
				if f.Rule == BlockedWordRule {
					n++
				}
			}
			if n != tc.want {
				t.Fatalf("blocked-word findings on path %q = %d; want %d", tc.path, n, tc.want)
			}
		})
	}
}

// TestCleanPathsStillPass holds the path rule to its refusal only: paths with no
// blocked word and clean content give no finding, and in a scan that holds one
// blocked path and one clean path, exactly the blocked one is reported.
func TestCleanPathsStillPass(t *testing.T) {
	blocked := mustBlocked(t)
	clean := []string{"docs/readme.md", "crew/alpha/readme.md"}
	fsys := fstest.MapFS{}
	for _, p := range clean {
		fsys[p] = &fstest.MapFile{Data: []byte("plain text\n")}
	}
	got, err := Scan(fsys, clean, DefaultRules(), blocked, nil)
	if err != nil {
		t.Fatalf("scan clean paths: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("findings %v; want none for clean paths", got)
	}

	flagged := "docs/" + namePiece + ".md"
	fsys[flagged] = &fstest.MapFile{Data: []byte("plain text\n")}
	got, err = Scan(fsys, append(clean, flagged), DefaultRules(), blocked, nil)
	if err != nil {
		t.Fatalf("scan mixed paths: %v", err)
	}
	if len(got) != 1 || got[0].Path != flagged || got[0].Rule != BlockedWordRule {
		t.Fatalf("findings %v; want exactly one %s finding on %s", got, BlockedWordRule, flagged)
	}
}
