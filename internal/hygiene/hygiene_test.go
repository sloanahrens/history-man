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
		`URL git@github.com:` + handlePiece + `/history-man`,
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

// TestAllowlistIsValid drives the refusal branches of the allowlist check and
// confirms the usable entries are accepted. An entry with no path, rule or
// reason, a file-scoped excuse for a line rule, a malformed digest, a stale
// line digest and a path that names no tracked file or binary all fail.
func TestAllowlistIsValid(t *testing.T) {
	line := "the fixture line"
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
			err := ValidateAllow(tc.allow, fsys, paths)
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
