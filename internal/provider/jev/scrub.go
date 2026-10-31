package jev

import (
	"regexp"
	"strings"
	"unicode"
)

// Scrub replaces what must not leave the machine with a placeholder, so a
// rerank can still be sent to the hosted Jev endpoint when a passage or a
// query happens to carry a secret. It is off unless the rerank block says
// {"scrub": true}: with the switch off the request bytes are unchanged.
//
// The rules, in the order they run, are a copy of gastown's
// internal/jev/scrub: hm is a separate module and cannot import it, so the two
// copies are kept in sync by hand. scrub_test.go's scrubCases and mustRedact
// are the fixture the gastown copy's own test is written against, so a rule
// that goes missing in either copy turns a row red in that copy.
//
//   - a private key block;
//   - an Authorization header's value, and any Bearer value;
//   - a Cookie or Set-Cookie header's value, keeping the cookie name (every
//     pair of a Cookie header, only the first of a Set-Cookie header);
//   - a URL's user info (scheme://user:password@host keeps only the host);
//   - a JWT (three dot-separated base64url parts, the first starting eyJ);
//   - a vendor key prefix: sk-, gh?_ and github_pat_, xox?- and AKIA keys;
//   - a NAME=value or NAME: value whose name holds key, token, secret,
//     password or credential as a whole word, case-insensitively, wherever the
//     name sits: a CLI flag (--api-key=V), a query string (?api_key=V), a
//     quoted JSON field or a header (X-Api-Key: V). The value is the
//     credential's, so it runs to white space and is removed whole even when
//     it holds ; , or &; the one exception is a parameter that follows ? or &
//     in a query string, where the next & ends it and the parameters after it
//     survive. A quoted value runs to its quote, and a value that opens a
//     bracket runs to the matching close, so a list or an earlier rule's
//     marker is taken whole. A ":" separator may continue onto the next line
//     when that line is indented, which is how YAML writes a value ("password:"
//     then "  hunter2"); an "=" never does. A bare key or keys is a credential,
//     and a name that counts a quantity with a counter word beside its token
//     word (tokens_used, max_tokens) or only contains the letters (keyboard,
//     passwordless) is kept. pass and pwd name a password only beside a second
//     word that is not a counter (DB_PASS, mysql_pwd), and any word of a name
//     ending in password, passwd, secret or token (PGPASSWORD, GITHUBTOKEN,
//     SLACK_BOTTOKEN) is a credential. A --pass or --pwd flag takes its value
//     as the next word or after an =, so "--pass hunter2" is redacted too;
//   - key material: a base64-like run of 40 or more characters that mixes
//     upper case, lower case and digits. A single-case path, slug or
//     identifier and a bare 40 or 64 character hex string (a commit id, kept
//     unless a credential word directly precedes it or is glued to it:
//     token0123...) are kept: redacting them would bias the measurement the
//     switch exists for. Hex of any other length from 41 characters up is key
//     material (a 48 or 128 digit key) and is redacted;
//   - an email address;
//   - a home directory (/Users/<name>, /home/<name>), rewritten to /~/. It is
//     matched at a boundary (white space, a quote, a bracket, a backtick, a
//     pipe, a separator or a file:// scheme), so a URL's /home/ segment is not
//     mistaken for one, and the account name runs to the next delimiter, so a
//     non-ASCII name is removed whole.
//
// Later rules see the earlier rules' placeholders, so a value is rewritten
// once and never half-matched.
func Scrub(s string) string {
	if s == "" {
		return s
	}
	s = privateKeyBlock.ReplaceAllString(s, "[redacted private key]")
	s = authHeader.ReplaceAllString(s, "Authorization: [redacted]")
	s = bearerValue.ReplaceAllString(s, "Bearer [redacted]")
	s = scrubCookies(s)
	s = urlUserInfo.ReplaceAllString(s, "${1}[redacted]@")
	s = jwtShape.ReplaceAllString(s, "[redacted jwt]")
	s = vendorKey.ReplaceAllString(s, "[redacted key]")
	s = credentialFlag.ReplaceAllString(s, "${1}${2}${3}[redacted]")
	s = scrubAssignments(s)
	s = scrubLongTokens(s)
	s = emailShape.ReplaceAllString(s, "[redacted email]")
	s = homePrefix.ReplaceAllString(s, "${1}/~/")
	return s
}

// redactedValue is what the assignment rule leaves in place of a value; the
// other rules have markers of their own.
const redactedValue = "[redacted]"

var (
	privateKeyBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	authHeader      = regexp.MustCompile(`(?i)\bauthorization\s*:\s*(?:(?:bearer|basic|token)\s+)?[^\s"',;]+`)
	bearerValue     = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	// cookieHeader matches a Cookie or Set-Cookie name and its colon; the
	// pairs after it are read by cookiePair and cookieSep.
	cookieHeader = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_-])((?:set-)?cookie)([ \t]*:[ \t]*)`)
	// cookiePair reads a name and its value; a quoted value runs to its
	// closing quote, so a space inside the quotes stays in the value.
	cookiePair = regexp.MustCompile(`^[^\s=;]+=(?:"[^"\r\n]*"[^\s;]*|[^\s;]+)`)
	cookieSep  = regexp.MustCompile(`^[ \t]*;[ \t]*`)
	// credentialFlag matches a --pass or --pwd flag and its value, as the next
	// word or after an =. pass and pwd alone are not credential names, so the
	// flag form is the only place they are redacted.
	credentialFlag = regexp.MustCompile(`(^|[\s"'(\[{\x60])(--(?:pass|pwd))([ \t]+|=)([^\s"'\x60-][^\s"'\x60]*)`)
	urlUserInfo    = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/?#@\s]+@`)
	jwtShape       = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	vendorKey      = regexp.MustCompile(`\b(?:sk|rk|pk)-[A-Za-z0-9_-]{16,}` +
		`|\bgh[pousr]_[A-Za-z0-9]{20,}` +
		`|\bgithub_pat_[A-Za-z0-9_]{20,}` +
		`|\bxox[abposr]-[A-Za-z0-9-]{10,}` +
		`|\bAKIA[0-9A-Z]{16}\b` +
		`|\bAIza[0-9A-Za-z_-]{35}`)
	// assignmentStart matches the name and the separator of a NAME=value or
	// NAME: value assignment. The name may follow a space, a delimiter, a query
	// string's ? or &, a bracket or backtick, the dashes of a command-line flag
	// (--api-key=VALUE), or the start of the scan, which is where a name that
	// follows another name's separator sits (x=1;password=2). A ":" separator
	// may continue onto the next line when that line is indented; an "=" never
	// does. The value is consumed separately by assignmentValue, so a query
	// string's later parameters survive.
	assignmentStart = regexp.MustCompile("(^|[\\s;,&?(\\[{`\"'-])([\"']?)([A-Za-z0-9_][A-Za-z0-9_.\\-]*)([\"']?)(?:[ \\t]*:[ \\t]*(?:\\r?\\n[ \\t]+)?|[ \\t]*=[ \\t]*)")
	longToken       = regexp.MustCompile(`[A-Za-z0-9+/=_-]{40,}`)
	// credentialBefore matches a credential word that directly precedes a
	// token: only separators between the word and the token.
	credentialBefore = regexp.MustCompile(`(?i)(?:key|token|secret|password|passwd|credential|auth)[\s"'=:_-]*$`)
	emailShape       = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}\b`)
	// homePrefix matches a home directory at a boundary: white space, an
	// opening quote, bracket, backtick or angle bracket, a pipe, a separator,
	// or a file:// scheme. The account name is every character up to the next
	// delimiter, so a non-ASCII name is removed whole.
	homePrefix = regexp.MustCompile("(^|[\\s\"'(=:,;`\\[{<>|]|file://)/(?:Users|home)/[^/\\s\"'`)\\]}>,;:]+/?")
)

// scrubAssignments replaces the value of an assignment whose name names a
// credential, keeping the name, its quotes and the separator.
//
// The scan runs left to right. A credential assignment consumes its value; any
// other name consumes only its own name and separator, so the scan resumes at
// the character after them and a credential name that follows directly still
// finds the start it needs (x=1;password=2, a=b,token=c).
func scrubAssignments(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	pos := 0
	for pos < len(s) {
		m := assignmentStart.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			break
		}
		name := s[pos+m[6] : pos+m[7]]
		// The boundary character tells a query string's parameter from a
		// bare assignment: only there does an & end the value.
		boundary := s[pos+m[2] : pos+m[3]]
		start := pos + m[1] // the end of the name and its separator
		sepFrom := pos + m[9]
		b.WriteString(s[pos:start])
		pos = start
		if !credentialName(name) {
			continue
		}
		query := boundary == "?" || boundary == "&"
		if end := nestedMappingEnd(s, sepFrom, start); end > start {
			// A mapping under a credential key: every value in it is the
			// credential's, not only the first token.
			b.WriteString(redactedValue)
			pos = end
			continue
		}
		if end, quoted := assignmentValue(s, start, query); end > start {
			if quoted {
				b.WriteString(s[start : start+1])
				b.WriteString(redactedValue)
				b.WriteString(s[end-1 : end])
			} else {
				b.WriteString(redactedValue)
			}
			pos = end
		}
	}
	b.WriteString(s[pos:])
	return b.String()
}

// scrubCookies replaces the value of each cookie in a Cookie header and the
// value of the cookie in a Set-Cookie header, keeping the cookie names and the
// attributes after the first pair (Path=/). A Cookie header is a run of
// name=value pairs joined by ;, so every pair is read; a Set-Cookie header
// carries one pair before its attributes, so only that pair is read.
func scrubCookies(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	pos := 0
	for pos < len(s) {
		m := cookieHeader.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			break
		}
		setCookie := strings.EqualFold(s[pos+m[4]:pos+m[5]], "set-cookie")
		start := pos + m[1]
		b.WriteString(s[pos:start])
		pos = start
		for {
			pair := cookiePair.FindStringIndex(s[pos:])
			if pair == nil {
				break
			}
			eq := strings.IndexByte(s[pos:pos+pair[1]], '=')
			value := s[pos+eq+1 : pos+pair[1]]
			b.WriteString(s[pos : pos+eq+1])
			if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
				b.WriteString(`"` + redactedValue + `"`)
			} else {
				b.WriteString(redactedValue)
			}
			pos += pair[1]
			if setCookie {
				break
			}
			sep := cookieSep.FindStringIndex(s[pos:])
			if sep == nil {
				break
			}
			b.WriteString(s[pos : pos+sep[1]])
			pos += sep[1]
		}
	}
	b.WriteString(s[pos:])
	return b.String()
}

// nestedMapping matches the first line of a YAML mapping nested under a key: a
// name, its colon and a value or the end of the line.
var nestedMapping = regexp.MustCompile("^[\"']?[A-Za-z0-9_][A-Za-z0-9_.\\-]*[\"']?[ \\t]*:(?:[ \\t]|\\r?\\n|$)")

// nestedMappingEnd returns the end of a mapping nested under a credential key,
// or start when the value is not one. sepFrom..start is the separator after the
// key's name; it must have continued onto an indented next line whose first
// content is itself a name and a colon. The block runs through every following
// line indented at least as far as that first one, so `credentials:` over
// `user: alice` and `pass: x` redacts both values and stops at the first line
// that is dedented or blank.
func nestedMappingEnd(s string, sepFrom, start int) int {
	nl := strings.LastIndexByte(s[sepFrom:start], '\n')
	if nl < 0 || !nestedMapping.MatchString(s[start:]) {
		return start
	}
	indent := start - (sepFrom + nl + 1)
	end := start
	for {
		eol := strings.IndexByte(s[end:], '\n')
		if eol < 0 {
			return len(s)
		}
		lineEnd := end + eol
		next := lineEnd + 1
		i := next
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i-next < indent || i >= len(s) || s[i] == '\n' || s[i] == '\r' {
			if lineEnd > start && s[lineEnd-1] == '\r' {
				lineEnd--
			}
			return lineEnd
		}
		end = i
	}
}

// assignmentValue returns the end of the value that starts at pos and whether
// it is quoted; end equals pos when no value follows.
//
// A quoted value runs to its closing quote or the end of the line, and a quote
// inside an unquoted value is just a character of it. A value that opens a
// bracket runs to the matching close by depth, or the end of the line, so a
// nested list is taken whole and a marker an earlier rule left is never
// half-matched, and text glued after the close belongs to the value too
// (valueTail). Any other value belongs to a credential name: it runs to white
// space, so a value that holds ; , or & is removed whole instead of half, with
// the query string's next & the one exception (query), where the parameters
// after it must survive.
func assignmentValue(s string, pos int, query bool) (end int, quoted bool) {
	if pos >= len(s) {
		return pos, false
	}
	switch q := s[pos]; q {
	case '"', '\'':
		for i := pos + 1; i < len(s); i++ {
			switch {
			case s[i] == '\\' && q == '"':
				i++
			case s[i] == q:
				if i == pos+1 {
					return pos, false // an empty value holds nothing
				}
				return i + 1, true
			case s[i] == '\n' || s[i] == '\r':
				return i, false // an unterminated quote still hides its value
			}
		}
		return len(s), false
	case '[', '(', '{':
		closing := closingBracket[q]
		depth := 0
		for i := pos; i < len(s); i++ {
			switch {
			case s[i] == q:
				depth++
			case s[i] == closing:
				if depth--; depth == 0 {
					return valueTail(s, i+1, query), false
				}
			case s[i] == '\n' || s[i] == '\r':
				return i, false // a bracket value ends with its line
			}
		}
		return len(s), false
	}
	return valueTail(s, pos, query), false
}

// valueTail returns the end of the unquoted text from pos: the next white
// space, or with query set the next &. It runs both for a plain value and for
// the text after a bracket group, so "[redacted key].tail" is consumed whole.
// A placeholder an earlier rule left is one unit even though it holds a space
// ("[redacted key]"), so the value never stops inside it.
func valueTail(s string, pos int, query bool) int {
	for i := pos; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			return i
		case '&':
			if query {
				return i
			}
		case '[':
			if strings.HasPrefix(s[i:], "[redacted") {
				if j := strings.IndexByte(s[i:], ']'); j > 0 {
					i += j
				}
			}
		}
	}
	return len(s)
}

// closingBracket pairs the bracket a value may open in with the one that ends
// it.
var closingBracket = map[byte]byte{'[': ']', '(': ')', '{': '}'}

// scrubLongTokens redacts the long runs that are key material and keeps the
// ones that are ordinary text, deciding each with the text that precedes it.
func scrubLongTokens(s string) string {
	idx := longToken.FindAllStringIndex(s, -1)
	if len(idx) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range idx {
		b.WriteString(s[last:m[0]])
		if redactToken(s[m[0]:m[1]], s[:m[0]]) {
			b.WriteString("[redacted token]")
		} else {
			b.WriteString(s[m[0]:m[1]])
		}
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// redactToken reports whether a longToken match is key material rather than a
// path, a slug, an identifier or a commit id; before is the text ahead of it.
// A hex run is a commit id only at exactly 40 or 64 digits and only when no
// credential word directly precedes it: "key 1a2b..." names a key, and a hex
// run of any other length is key material. A credential word glued to a
// commit-shaped hex run names a key too (token0123...). Anything else is key
// material when it mixes the classes: 40 characters of one case (a hyphenated
// slug, a lowercase path) are ordinary history text, and redacting them would
// take real query words out of the measurement.
func redactToken(s, before string) bool {
	if credentialGluedHex(s) {
		return true
	}
	if isHex(s) {
		if commitID(s) {
			return credentialBefore.MatchString(before)
		}
		return true
	}
	var upper, lower, digit bool
	for _, c := range s {
		switch {
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= '0' && c <= '9':
			digit = true
		}
	}
	return upper && lower && digit
}

// gluedCredentialWords are the credential words a long run can start with,
// longest first so a plural is tested before its singular.
var gluedCredentialWords = []string{
	"credentials", "credential", "passwords", "password", "passwd",
	"secrets", "secret", "tokens", "token", "keys", "key", "auth",
}

// credentialGluedHex reports whether s is a credential word glued to a bare 40
// or 64 digit hex value: token0123... names a token, not a commit id.
func credentialGluedHex(s string) bool {
	lower := strings.ToLower(s)
	for _, word := range gluedCredentialWords {
		if strings.HasPrefix(lower, word) && commitID(s[len(word):]) {
			return true
		}
	}
	return false
}

// isHex reports whether s is only hex digits.
func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// credentialName reports whether a field name names a credential, however its
// words are separated: api_token, APIKey, db.password, apikey.
//
// A name made of a credential word and a counter is a count and is kept, and a
// name with no credential word at all (keyboard, monkey, passwordless) is a
// word that happens to hold the letters; every other shape holding a
// credential word is redacted.
func credentialName(name string) bool {
	words := nameWords(name)
	if len(words) == 0 {
		return false
	}
	if countedName(words) {
		return false
	}
	if len(words) == 1 {
		return compoundCredentialNames[words[0]] || credentialWords[words[0]] || keyWords[words[0]] || credentialSuffix(words[0])
	}
	for _, w := range words {
		if credentialWords[w] || keyWords[w] || compoundCredentialNames[w] || credentialSuffix(w) {
			return true
		}
	}
	return passName(words)
}

// credentialSuffixes end a run-together one-word name that holds a password
// or a token: PGPASSWORD, GITHUBTOKEN. A suffix test is safe only for these
// words; "key" is left out, since it ends monkey and turkey.
var credentialSuffixes = []string{"password", "passwd", "secret", "token"}

// credentialSuffix reports whether a one-word name ends in a credential word.
func credentialSuffix(word string) bool {
	for _, suffix := range credentialSuffixes {
		if strings.HasSuffix(word, suffix) {
			return true
		}
	}
	return false
}

// passName reports whether words hold pass or pwd beside a second word that
// is not a counter: db_pass, redis.pass, mysql_pwd. Alone, or with a counter
// (pass_count, pass_len), the word is kept: a test result or a length, not a
// password.
func passName(words []string) bool {
	for i, w := range words {
		if w != "pass" && w != "pwd" {
			continue
		}
		for j, other := range words {
			if j != i && !counterWords[other] {
				return true
			}
		}
	}
	return false
}

// nameWords splits a field name on non-alphanumeric runes and at camelCase
// boundaries, returning lower-case words.
func nameWords(name string) []string {
	chunks := strings.FieldsFunc(name, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var words []string
	for _, chunk := range chunks {
		start := 0
		runes := []rune(chunk)
		for i := 1; i < len(runes); i++ {
			prev, cur := runes[i-1], runes[i]
			boundary := unicode.IsLower(prev) && unicode.IsUpper(cur)
			if !boundary && unicode.IsUpper(prev) && unicode.IsUpper(cur) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
				boundary = true
			}
			if boundary {
				words = append(words, strings.ToLower(string(runes[start:i])))
				start = i
			}
		}
		words = append(words, strings.ToLower(string(runes[start:])))
	}
	return words
}

// credentialWords name a credential on their own; a field name that contains
// one of them as a word holds a credential. A bare "key" is a credential too
// (keyWords): a map key or cache key loses its value to a marker, which is the
// cost of never letting a secret named "key" leave the machine.
var credentialWords = map[string]bool{
	"credential":  true,
	"credentials": true,
	"passwd":      true,
	"password":    true,
	"passwords":   true,
	"secret":      true,
	"secrets":     true,
	"token":       true,
	"tokens":      true,
}

// compoundCredentialNames catch a run-together name ("apikey", "authtoken")
// whose words never got separated. The list is explicit because a suffix test
// would claim "monkey" for ending in "key".
var compoundCredentialNames = map[string]bool{
	"accesskey":       true,
	"apisecret":       true,
	"apitoken":        true,
	"authsecret":      true,
	"bearertoken":     true,
	"clientkey":       true,
	"encryptionkey":   true,
	"secretaccesskey": true,
	"sessiontoken":    true,
	"signingsecret":   true,
	"sshkey":          true,
	"webhooksecret":   true,
	"accesstoken":     true,
	"apikey":          true,
	"apikeys":         true,
	"appsecret":       true,
	"authkey":         true,
	"authtoken":       true,
	"clientsecret":    true,
	"dbpassword":      true,
	"idtoken":         true,
	"masterkey":       true,
	"passphrase":      true,
	"privatekey":      true,
	"refreshtoken":    true,
	"secretkey":       true,
	"signingkey":      true,
	"userpassword":    true,
}

// keyWords name a key: "key", "keys" and any name that holds one as a word
// ("api_key", "secret-key") are credentials.
var keyWords = map[string]bool{"key": true, "keys": true}

// counterWords count something rather than hold it. A name built from a
// credential word plus one of these is a quantity ("tokens_used", "maxTokens",
// "input_tokens"), not a secret, so redacting it would replace signal with a
// marker.
var counterWords = map[string]bool{
	"budget":     true,
	"completion": true,
	"count":      true,
	"counts":     true,
	"input":      true,
	"len":        true,
	"length":     true,
	"limit":      true,
	"limits":     true,
	"max":        true,
	"min":        true,
	"num":        true,
	"number":     true,
	"output":     true,
	"prompt":     true,
	"size":       true,
	"total":      true,
	"used":       true,
}

// tokenWords are the credential words a counter may count.
var tokenWords = map[string]bool{"token": true, "tokens": true}

// countedName reports whether words name a quantity: a counter word directly
// beside a token word ("token_count", "maxTokens", "input_tokens"). The
// counter has to touch the token word it counts, and every other credential
// word in the name has to be a token word too: a key word, another credential
// word or a run-together credential name makes it a credential again
// ("max_key", "api_key_len", "secret_tokens_count").
func countedName(words []string) bool {
	for i, w := range words {
		if !tokenWords[w] {
			continue
		}
		adjacent := (i > 0 && counterWords[words[i-1]]) || (i+1 < len(words) && counterWords[words[i+1]])
		if !adjacent {
			continue
		}
		for _, other := range words {
			if tokenWords[other] || counterWords[other] {
				continue
			}
			if credentialWords[other] || keyWords[other] || compoundCredentialNames[other] {
				return false
			}
		}
		return true
	}
	return false
}

// commitID reports whether s is a bare commit id: 40 or 64 hex characters,
// which is what a sha-1 or sha-256 id looks like and what a passage about
// history is full of.
func commitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}
