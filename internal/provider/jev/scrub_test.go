package jev

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// scrubCases is the shared fixture for the rule list: one positive and one
// negative row per rule, in the order Scrub applies them. It is plain data so
// the gastown copy of the scrubber can be compared against it by hand; a rule
// that goes missing here turns its rows red.
var scrubCases = []struct {
	rule, in, want string
}{
	{
		rule: "private key block",
		in:   "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXk=\n-----END OPENSSH PRIVATE KEY-----",
		want: "[redacted private key]",
	},
	{
		rule: "private key block: prose about one",
		in:   "the key file is mode 600, so a private key never leaves the host",
		want: "the key file is mode 600, so a private key never leaves the host",
	},
	{
		rule: "authorization header",
		in:   "Authorization: Bearer abc123def456ghi",
		want: "Authorization: [redacted]",
	},
	{
		rule: "authorization header: the word alone",
		in:   "the authorization header is optional",
		want: "the authorization header is optional",
	},
	{
		rule: "bearer value",
		in:   "sent with Bearer abc123def456ghi",
		want: "sent with Bearer [redacted]",
	},
	{
		rule: "bearer value: the word alone",
		in:   "the bearer of bad news arrives late",
		want: "the bearer of bad news arrives late",
	},
	{
		rule: "url user info",
		in:   "postgres://hm:hunter2@localhost:5433/hm",
		want: "postgres://[redacted]@localhost:5433/hm",
	},
	{
		rule: "url user info: a url without one",
		in:   "https://api.typesafe.ai/v1/systemone",
		want: "https://api.typesafe.ai/v1/systemone",
	},
	{
		rule: "jwt",
		in:   "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.dBjftJeZ4CVPmB92K27uhbUJU1p1r_wW1gFWFOEjXk end",
		want: "token [redacted jwt] end",
	},
	{
		rule: "jwt: prose about one",
		in:   "a JWT has three dot-separated parts",
		want: "a JWT has three dot-separated parts",
	},
	{
		rule: "vendor key prefix sk-",
		in:   "the key is sk-proj-abcdefghijklmnopqrstuvwxyz.",
		want: "the key is [redacted key].",
	},
	{
		rule: "vendor key prefix ghp_",
		in:   "export GITHUB=ghp_0123456789abcdefghijklmnopqrstuvwx",
		want: "export GITHUB=[redacted key]",
	},
	{
		rule: "vendor key prefix: the prefix alone",
		in:   "sk- is the prefix of a Stripe key",
		want: "sk- is the prefix of a Stripe key",
	},
	{
		rule: "NAME=value with a secret name",
		in:   "JEV_API_KEY=abc123",
		want: "JEV_API_KEY=[redacted]",
	},
	{
		rule: "NAME=value: a name that holds none of the words",
		in:   "timeout=30 seconds",
		want: "timeout=30 seconds",
	},
	{
		rule: "long token",
		in:   "session c2VjcmV0LXZhbHVlLXRoYXQtaXMtZm9ydHktY2hhcnMtbG9uZw== here",
		want: "session [redacted token] here",
	},
	{
		rule: "long token: a 40 character commit id is kept",
		in:   "commit 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b landed",
		want: "commit 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b landed",
	},
	{
		rule: "long token: a 64 character id is kept",
		in:   "sha 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b1f0f8b7e3e3a2b1c0d9e8f7a landed",
		want: "sha 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b1f0f8b7e3e3a2b1c0d9e8f7a landed",
	},
	{
		rule: "long token: a hex value assigned to token",
		in:   "TOKEN=9f86d081884c7d659a2feaa0c55ad015a3bf4f1b",
		want: "TOKEN=[redacted]",
	},
	{
		rule: "email address",
		in:   "write to alice@example.com for access",
		want: "write to [redacted email] for access",
	},
	{
		rule: "email address: a bare @ is not one",
		in:   "the @ sign is not an address",
		want: "the @ sign is not an address",
	},
	{
		rule: "home directory",
		in:   "see /Users/alice/src/hm/README.md",
		want: "see /~/src/hm/README.md",
	},
	{
		rule: "home directory: a relative path",
		in:   "src/hm is relative",
		want: "src/hm is relative",
	},
}

func TestScrubRules(t *testing.T) {
	for _, c := range scrubCases {
		if got := Scrub(c.in); got != c.want {
			t.Errorf("%s:\n in   %q\n got  %q\n want %q", c.rule, c.in, got, c.want)
		}
	}
}

// The switch is what keeps the request unchanged: with scrub false the posted
// bytes are exactly the fixture the client has always sent, and with it true
// the query and every passage go out scrubbed and nothing else moves.
func TestRerankScrubSwitch(t *testing.T) {
	const (
		query = "why did JEV_API_KEY=abc123 fail for alice@example.com"
		doc0  = "dolt server hang on push lock file"
		doc1  = "the deploy used PASSWORD=hunter2 from /Users/alice/hm.env"
	)
	if want := "why did JEV_API_KEY=[redacted] fail for [redacted email]"; Scrub(query) != want {
		t.Fatalf("scrubbed query %q, want %q", Scrub(query), want)
	}
	if want := "the deploy used PASSWORD=[redacted] from /~/hm.env"; Scrub(doc1) != want {
		t.Fatalf("scrubbed passage %q, want %q", Scrub(doc1), want)
	}

	// The handler runs in its own goroutine, where t.Fatal is not allowed; a
	// read failure is recorded and checked from the test goroutine instead,
	// and the bodies are guarded because the test reads them after the calls.
	var mu sync.Mutex
	var bodies []string
	var readErr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			mu.Lock()
			readErr = err
			mu.Unlock()
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(raw))
		answerAll(t, w, r, 1, 1)
	}))
	defer srv.Close()

	for _, scrub := range []bool{false, true} {
		f := newFixture(t, srv)
		f.rr.Scrub = scrub
		if _, err := f.rr.Rerank(context.Background(), query, []string{doc0, doc1}); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	got := append([]string(nil), bodies...)
	rdErr := readErr
	mu.Unlock()
	if rdErr != nil {
		t.Fatalf("reading a request body: %v", rdErr)
	}
	if len(got) != 2 {
		t.Fatalf("%d requests, want 2", len(got))
	}
	// Off: byte for byte the request the client sent before the switch.
	const plain = `{"state":{"query":"why did JEV_API_KEY=abc123 fail for alice@example.com","candidates":[` +
		`{"n":1,"text":"dolt server hang on push lock file"},` +
		`{"n":2,"text":"the deploy used PASSWORD=hunter2 from /Users/alice/hm.env"}]},` +
		`"model":"jev-1.13.0","questions":{` +
		`"1":{"type":"noul","instructions":"Candidate 1 answers the query"},` +
		`"2":{"type":"noul","instructions":"Candidate 2 answers the query"}}}`
	if got[0] != plain {
		t.Fatalf("unscrubbed body:\n got %s\nwant %s", got[0], plain)
	}
	// On: the same request with the secrets and the home path replaced.
	const scrubbed = `{"state":{"query":"why did JEV_API_KEY=[redacted] fail for [redacted email]","candidates":[` +
		`{"n":1,"text":"dolt server hang on push lock file"},` +
		`{"n":2,"text":"the deploy used PASSWORD=[redacted] from /~/hm.env"}]},` +
		`"model":"jev-1.13.0","questions":{` +
		`"1":{"type":"noul","instructions":"Candidate 1 answers the query"},` +
		`"2":{"type":"noul","instructions":"Candidate 2 answers the query"}}}`
	if got[1] != scrubbed {
		t.Fatalf("scrubbed body:\n got %s\nwant %s", got[1], scrubbed)
	}
}
