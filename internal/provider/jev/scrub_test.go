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
		rule: "NAME=value: a bare key",
		in:   "key=cache-key-1",
		want: "key=[redacted]",
	},
	{
		rule: "NAME=value: keyboard is not a key",
		in:   "keyboard=us",
		want: "keyboard=us",
	},
	{
		rule: "NAME=value: a run-together name",
		in:   "apikey=abc123",
		want: "apikey=[redacted]",
	},
	{
		rule: "NAME=value: a plural name",
		in:   "DB_SECRETS=hunter2",
		want: "DB_SECRETS=[redacted]",
	},
	{
		rule: "NAME=value: a counted name is a quantity",
		in:   "tokens_used=42 max_tokens=4096 token_count: 12",
		want: "tokens_used=42 max_tokens=4096 token_count: 12",
	},
	{
		rule: "NAME=value: a counter beside another credential word",
		in:   "secret_count=2",
		want: "secret_count=[redacted]",
	},
	{
		rule: "NAME=value: a counter beside a bare key is still a credential",
		in:   "max_key=abc123 api_key_len=32 key_count=3",
		want: "max_key=[redacted] api_key_len=[redacted] key_count=[redacted]",
	},
	{
		rule: "NAME=value: a counter beside a run-together credential name is still a credential",
		in:   "apikey_count=5",
		want: "apikey_count=[redacted]",
	},
	{
		rule: "NAME=value: a counted camelCase token is a quantity",
		in:   "maxTokens=4096",
		want: "maxTokens=4096",
	},
	{
		rule: "NAME=value: each run-together credential name is redacted",
		in:   "accesskey=a1 authtoken=a2 clientsecret=a3 sessiontoken=a4 webhooksecret=a5",
		want: "accesskey=[redacted] authtoken=[redacted] clientsecret=[redacted] sessiontoken=[redacted] webhooksecret=[redacted]",
	},
	{
		rule: "NAME=value: a run-together name ending in key is not a suffix match",
		in:   "monkey=x turkey=1 keyboard=us",
		want: "monkey=x turkey=1 keyboard=us",
	},
	{
		rule: "NAME=value: an unquoted value runs past a stray quote",
		in:   `password=abc"def ghi`,
		want: "password=[redacted] ghi",
	},
	{
		rule: "NAME=value after a CLI flag",
		in:   "run --api-key=abcd1234efgh --token=zzzz9999",
		want: "run --api-key=[redacted] --token=[redacted]",
	},
	{
		rule: "NAME=value in a query string",
		in:   "GET /v1/items?id=7&api_key=abcd1234efgh&page=2",
		want: "GET /v1/items?id=7&api_key=[redacted]&page=2",
	},
	{
		rule: "NAME=value in a query string: a name that is not a credential",
		in:   "GET /v1/items?id=7&page=2",
		want: "GET /v1/items?id=7&page=2",
	},
	{
		rule: "colon form: a JSON password",
		in:   `"password": "hunter2"`,
		want: `"password": "[redacted]"`,
	},
	{
		rule: "colon form: an api key header",
		in:   "X-Api-Key: 0123456789abcdef0123456789abcdef",
		want: "X-Api-Key: [redacted]",
	},
	{
		rule: "NAME=value: an empty value holds nothing",
		in:   `password=""`,
		want: `password=""`,
	},
	{
		rule: "NAME=value: an assignment with no value",
		in:   "token=",
		want: "token=",
	},
	{
		rule: "NAME=value: an escaped quote inside the value",
		in:   `password="a\"b"`,
		want: `password="[redacted]"`,
	},
	{
		rule: "NAME=value: an unterminated quote hides its value",
		in:   `password="abc123`,
		want: "password=[redacted]",
	},
	{
		rule: "NAME=value: an unterminated quote ends at the newline",
		in:   "password=\"abc\nnext=1",
		want: "password=[redacted]\nnext=1",
	},
	{
		rule: "NAME=value: a bracket value is taken whole",
		in:   "key=[unclosed",
		want: "key=[redacted]",
	},
	{
		rule: "NAME=value: a later assignment inside a replaced value is skipped",
		in:   "password=(key=1)",
		want: "password=[redacted]",
	},
	{
		rule: "NAME=value: a bracketed value is taken to its matching close",
		in:   "key=[outer [inner] tail]",
		want: "key=[redacted]",
	},
	{
		rule: "NAME=value: an unquoted credential value runs past a semicolon and a comma",
		in:   "password=ab;cd,ef ghi",
		want: "password=[redacted] ghi",
	},
	{
		rule: "NAME=value: a token another rule redacted leaves no tail after it",
		in:   "password=ghp_abcdefghijklmnopqrstuvwxyz0123456789.extra-hunter2",
		want: "password=[redacted]",
	},
	{
		rule: "NAME=value: a key another rule redacted inside the value leaves no tail",
		in:   "secret=abc-AKIAABCDEFGHIJKLMNOP-tail",
		want: "secret=[redacted]",
	},
	{
		rule: "NAME=value in a query string: the next & still ends the value",
		in:   "GET /v1/items?api_key=ab;cd&page=2",
		want: "GET /v1/items?api_key=[redacted]&page=2",
	},
	{
		rule: "NAME=value: a credential name that follows another name's separator",
		in:   "x=1;password=2 a=b,token=c next=secret=y",
		want: "x=1;password=[redacted] a=b,token=[redacted] next=secret=[redacted]",
	},
	{
		rule: "colon form: a value on the next indented line",
		in:   "password:\n  hunter2",
		want: "password:\n  [redacted]",
	},
	{
		rule: "colon form: a mapping nested under a credential key is redacted whole, every child's value",
		in:   "credentials:\n  user: alice\n  pass: hunter2",
		want: "credentials:\n  [redacted]",
	},
	{
		rule: "colon form: the nested block stops at the first dedented line, which keeps its own value",
		in:   "secrets:\n  db:\n    host: h\n    password: p\nnext: ok",
		want: "secrets:\n  [redacted]\nnext: ok",
	},
	{
		rule: "colon form: the nested block stops at a blank line and a CRLF line end is kept",
		in:   "credentials:\r\n  user: alice\r\n\r\nmore: text",
		want: "credentials:\r\n  [redacted]\r\n\r\nmore: text",
	},
	{
		rule: "colon form: a mapping under a name that is not a credential is kept",
		in:   "config:\n  user: alice\n  mode: fast",
		want: "config:\n  user: alice\n  mode: fast",
	},
	{
		rule: "colon form: a continuation line needs indentation, so the next name keeps its own value",
		in:   "password:\nnext_key: x",
		want: "password:\nnext_key: [redacted]",
	},
	{
		rule: "colon form: an equals sign never continues onto the next line",
		in:   "token=\nabc",
		want: "token=\nabc",
	},
	{
		rule: "NAME=value: a counter word apart from the token word does not exempt the name",
		in:   "max_session_tokens=5",
		want: "max_session_tokens=[redacted]",
	},
	{
		rule: "NAME=value: a counter beside another credential word is a credential",
		in:   "secret_tokens_count_leak=1",
		want: "secret_tokens_count_leak=[redacted]",
	},
	{
		rule: "NAME=value: pass beside a second word is a password",
		in:   "DB_PASS=hunter2hunter2",
		want: "DB_PASS=[redacted]",
	},
	{
		rule: "colon form: pass with a dotted name",
		in:   "REDIS_PASS: hunter2hunter2",
		want: "REDIS_PASS: [redacted]",
	},
	{
		rule: "NAME=value: pass after a dot",
		in:   "db.pass=hunter2hunter2",
		want: "db.pass=[redacted]",
	},
	{
		rule: "NAME=value: pwd beside a second word is a password",
		in:   "MYSQL_PWD=hunter2hunter2",
		want: "MYSQL_PWD=[redacted]",
	},
	{
		rule: "NAME=value: pass alone is kept",
		in:   "pass=3 fail=1 tests: pass: 12",
		want: "pass=3 fail=1 tests: pass: 12",
	},
	{
		rule: "NAME=value: pass beside a counter is a count",
		in:   "pass_count=3",
		want: "pass_count=3",
	},
	{
		rule: "CLI flag: a --pass value after a space",
		in:   "--pass hunter2hunter2",
		want: "--pass [redacted]",
	},
	{
		rule: "CLI flag: a --pwd value after an equals sign",
		in:   "run --pwd=hunter2hunter2 now",
		want: "run --pwd=[redacted] now",
	},
	{
		rule: "NAME=value: a run-together name ending in password",
		in:   "PGPASSWORD=hunter2hunter2",
		want: "PGPASSWORD=[redacted]",
	},
	{
		rule: "NAME=value: a run-together name ending in token",
		in:   "GITHUBTOKEN=abcd1234abcd1234",
		want: "GITHUBTOKEN=[redacted]",
	},
	{
		rule: "NAME=value: a run-together word ending in token in a multi-word name",
		in:   "SLACK_BOTTOKEN=hunter2hunter2",
		want: "SLACK_BOTTOKEN=[redacted]",
	},
	{
		rule: "NAME=value: a run-together word ending in password in a multi-word name",
		in:   "MY_PGPASSWORD=hunter2hunter2",
		want: "MY_PGPASSWORD=[redacted]",
	},
	{
		rule: "NAME=value: a token counter with a run-together word is a count",
		in:   "TOKEN_COUNT=5",
		want: "TOKEN_COUNT=5",
	},
	{
		rule: "NAME=value: a one-word name that only contains password is kept",
		in:   "passwordless=1",
		want: "passwordless=1",
	},
	{
		rule: "cookie header: the value, keeping the name",
		in:   "Cookie: sid=abcdef1234567890",
		want: "Cookie: sid=[redacted]",
	},
	{
		rule: "cookie header: every pair of the header",
		in:   "Cookie: a=1; sid=abcdef1234567890",
		want: "Cookie: a=[redacted]; sid=[redacted]",
	},
	{
		rule: "set-cookie header: the value, keeping the attributes",
		in:   "Set-Cookie: sid=abcdef1234567890; Path=/",
		want: "Set-Cookie: sid=[redacted]; Path=/",
	},
	{
		rule: "cookie header: a quoted value with a space is redacted whole",
		in:   `Cookie: a="d e f"; g=h`,
		want: `Cookie: a="[redacted]"; g=[redacted]`,
	},
	{
		rule: "cookie header: prose about one",
		in:   "the cookie banner is optional",
		want: "the cookie banner is optional",
	},
	{
		rule: "long token",
		in:   "session c2VjcmV0LXZhbHVlLXRoYXQtaXMtZm9ydHktY2hhcnMtbG9uZw== here",
		want: "session [redacted token] here",
	},
	{
		rule: "long token: a mixed-case run of 40 is key material",
		in:   "the session Zx9Qm2Lp7Rt4Wv8Bn3Kc6Jh1Fd5Gs0AaEeIiOoUu expired",
		want: "the session [redacted token] expired",
	},
	{
		rule: "long token: a slash in base64 is not a path",
		in:   "the session Zx9Qm2Lp7Rt4Wv8Bn3Kc6Jh1Fd5Gs0AaEeIoOuU/AbCd expired",
		want: "the session [redacted token] expired",
	},
	{
		rule: "long token: a long path is kept",
		in:   "read /ops/runbooks/deploy-the-service-onto-the-production-cluster.md first",
		want: "read /ops/runbooks/deploy-the-service-onto-the-production-cluster.md first",
	},
	{
		rule: "long token: a hyphenated slug is kept",
		in:   "the-long-hyphenated-identifier-that-names-the-behaviour",
		want: "the-long-hyphenated-identifier-that-names-the-behaviour",
	},
	{
		rule: "long token: a camelCase identifier is kept",
		in:   "parseTheLongConfigurationValueFromTheRequest",
		want: "parseTheLongConfigurationValueFromTheRequest",
	},
	{
		rule: "long token: a version and a branch name are kept",
		in:   "hm 0.4.1-beta.2+build.20261030-shared-release-candidate on polecat/herodotus/hm-27k+mvv6lixw",
		want: "hm 0.4.1-beta.2+build.20261030-shared-release-candidate on polecat/herodotus/hm-27k+mvv6lixw",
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
		rule: "long token: a hex value after a credential word",
		in:   "token: 0123456789abcdef0123456789abcdef01234567",
		want: "token: [redacted]",
	},
	{
		rule: "long token: a hex run glued to a credential word",
		in:   "token0123456789abcdef0123456789abcdef01234567",
		want: "[redacted token]",
	},
	{
		rule: "long token: a commit id is kept whatever the run beside it",
		in:   "keyboard 0123456789abcdef0123456789abcdef01234567",
		want: "keyboard 0123456789abcdef0123456789abcdef01234567",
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
	{
		rule: "home directory in backticks, brackets and a file url",
		in:   "see `/Users/lucy/app` and [/home/lucy/x] and file:///Users/lucy/y and <</Users/lucy/z>",
		want: "see `/~/app` and [/~/x] and file:///~/y and <</~/z>",
	},
	{
		rule: "home directory: a non-ASCII account name is removed whole",
		in:   "open /Users/josé/app now",
		want: "open /~/app now",
	},
	{
		rule: "home directory: a url's /home/ segment is not one",
		in:   "https://example.com/home/alice/repo",
		want: "https://example.com/home/alice/repo",
	},
}

func TestScrubRules(t *testing.T) {
	for _, c := range scrubCases {
		if got := Scrub(c.in); got != c.want {
			t.Errorf("%s:\n in   %q\n got  %q\n want %q", c.rule, c.in, got, c.want)
		}
	}
}

// The query path redacts a passage before it cuts it, and rerankBatch redacts
// again before it posts: the rules have to leave their own placeholders alone,
// or production would rewrite the text twice.
func TestScrubIsIdempotent(t *testing.T) {
	for _, c := range scrubCases {
		once := Scrub(c.in)
		if twice := Scrub(once); twice != once {
			t.Errorf("%s: a second pass changed %q to %q", c.rule, once, twice)
		}
	}
}

// mustRedact is the sync fixture between this copy of the rule list and
// gastown's internal/jev/scrub: both tests carry the same list, so a rule that
// goes missing from either copy turns a row red in that copy. Keep the two
// lists identical when either changes. The newline-separator and bracket-depth
// rows are newer than gastown's copy, which is being ported after this change.
var mustRedact = []string{
	"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXk=\n-----END OPENSSH PRIVATE KEY-----",
	"Authorization: Bearer abc123def456ghi",
	"sent with Bearer abc123def456ghi",
	"postgres://hm:hunter2@localhost:5433/hm",
	"token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.dBjftJeZ4CVPmB92K27uhbUJU1p1r_wW1gFWFOEjXk end",
	"the key is sk-proj-abcdefghijklmnopqrstuvwxyz.",
	"export GITHUB=ghp_0123456789abcdefghijklmnopqrstuvwx",
	"JEV_API_KEY=abc123",
	"key=cache-key-1",
	"run --api-key=abcd1234efgh",
	"GET /v1/items?id=7&api_key=abcd1234efgh&page=2",
	"session c2VjcmV0LXZhbHVlLXRoYXQtaXMtZm9ydHktY2hhcnMtbG9uZw== here",
	"token0123456789abcdef0123456789abcdef01234567",
	"token: 0123456789abcdef0123456789abcdef01234567",
	"write to alice@example.com for access",
	"see /Users/alice/src/hm/README.md",
	"open /Users/josé/app now",
	"password:\n  hunter2",
	"credentials:\n  user: alice\n  pass: hunter2",
	"password=ab;cd,ef ghi",
	"key=[outer [inner] tail]",
	"DB_PASS=hunter2hunter2",
	"REDIS_PASS: hunter2hunter2",
	"db.pass=hunter2hunter2",
	"--pass hunter2hunter2",
	"MYSQL_PWD=hunter2hunter2",
	"PGPASSWORD=hunter2hunter2",
	"GITHUBTOKEN=abcd1234abcd1234",
	"SLACK_BOTTOKEN=hunter2hunter2",
	"MY_PGPASSWORD=hunter2hunter2",
	"Cookie: sid=abcdef1234567890",
	"Cookie: a=\"d e f\"; g=h",
	"Set-Cookie: sid=abcdef1234567890; Path=/",
}

func TestScrubSyncFixture(t *testing.T) {
	for _, s := range mustRedact {
		if got := Scrub(s); got == s {
			t.Errorf("a string the shared list must redact was left alone: %q", s)
		}
	}
}

// Calls counts the calls the hosted client answered: --scrub-compare has to
// tell a run that never reached the reranker from one it scored nothing on.
func TestCallsCountsAnsweredCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answerAll(t, w, r, 1, 1)
	}))
	defer srv.Close()
	f := newFixture(t, srv)
	if got := f.rr.Calls(); got != 0 {
		t.Fatalf("calls = %d before a request, want 0", got)
	}
	if _, err := f.rr.Rerank(context.Background(), "q", []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if got := f.rr.Calls(); got != 1 {
		t.Fatalf("calls = %d after one Rerank, want 1", got)
	}
	if _, err := f.rr.Rerank(context.Background(), "q", nil); err != nil {
		t.Fatal(err)
	}
	if got := f.rr.Calls(); got != 1 {
		t.Fatalf("calls = %d after an empty Rerank, want 1: nothing was sent", got)
	}
}

// Redact is what the query path calls before it cuts a passage: the switch
// decides whether it rewrites, and off it must hand the text back untouched.
func TestRedactFollowsTheSwitch(t *testing.T) {
	const in = "Authorization: Bearer abc123def456ghi"
	if got := (&Reranker{}).Redact(in); got != in {
		t.Fatalf("off: %q, want %q", got, in)
	}
	if got, want := (&Reranker{Scrub: true}).Redact(in), "Authorization: [redacted]"; got != want {
		t.Fatalf("on: %q, want %q", got, want)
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
