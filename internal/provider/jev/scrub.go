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
//   - a URL's user info (scheme://user:password@host keeps only the host);
//   - a JWT (three dot-separated base64url parts, the first starting eyJ);
//   - a vendor key prefix: sk-, gh?_ and github_pat_, xox?- and AKIA keys;
//   - a NAME=value whose name holds key, token, secret, password or
//     credential, case-insensitively;
//   - the colon forms of the same: JSON "password": "...", YAML password: ...
//     and a header such as X-Api-Key: ..., where the key holds a credential
//     word as a whole word (tokens_used, passwordless and keyboard are not
//     credentials);
//   - key material: a base64-like run of 40 or more characters that mixes
//     upper case, lower case and digits. A single-case path, slug or
//     identifier and a bare 40 or 64 character hex string (a commit id, kept
//     unless a credential word directly precedes it) are kept: redacting them
//     would bias the measurement the switch exists for. Hex of any other
//     length from 41 characters up is key material (a 48 or 128 digit key)
//     and is redacted;
//   - an email address;
//   - a home directory (/Users/<name>, /home/<name>), rewritten to /~.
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
	s = urlUserInfo.ReplaceAllString(s, "${1}[redacted]@")
	s = jwtShape.ReplaceAllString(s, "[redacted jwt]")
	s = vendorKey.ReplaceAllString(s, "[redacted key]")
	s = assignment.ReplaceAllString(s, "${1}=[redacted]")
	s = colonAssignment.ReplaceAllStringFunc(s, redactColonForm)
	s = scrubLongTokens(s)
	s = emailShape.ReplaceAllString(s, "[redacted email]")
	s = homePrefix.ReplaceAllString(s, "/~")
	return s
}

var (
	privateKeyBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	authHeader      = regexp.MustCompile(`(?i)\bauthorization\s*:\s*(?:(?:bearer|basic|token)\s+)?[^\s"',;]+`)
	bearerValue     = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	urlUserInfo     = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/?#@\s]+@`)
	jwtShape        = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	vendorKey       = regexp.MustCompile(`\b(?:sk|rk|pk)-[A-Za-z0-9_-]{16,}` +
		`|\bgh[pousr]_[A-Za-z0-9]{20,}` +
		`|\bgithub_pat_[A-Za-z0-9_]{20,}` +
		`|\bxox[abposr]-[A-Za-z0-9-]{10,}` +
		`|\bAKIA[0-9A-Z]{16}\b` +
		`|\bAIza[0-9A-Za-z_-]{35}`)
	assignment = regexp.MustCompile(`(?i)\b([A-Za-z0-9_.-]*(?:key|token|secret|password|passwd|credential)[A-Za-z0-9_.-]*)\s*=\s*(?:"[^"]*"|'[^']*'|\S+)`)
	longToken  = regexp.MustCompile(`[A-Za-z0-9+/=_-]{40,}`)
	// colonAssignment finds KEY: value and "KEY": "value" where KEY merely
	// contains a credential word; redactColonForm then decides whether the key
	// holds one as a whole word.
	colonAssignment = regexp.MustCompile(`(?i)("?)([A-Za-z0-9_.-]*(?:key|token|secret|password|passwd|credential)[A-Za-z0-9_.-]*)("?)\s*:\s*("[^"]*"|'[^']*'|[^\s,}\]]+)`)
	// credentialBefore matches a credential word that directly precedes a
	// token: only separators between the word and the token.
	credentialBefore = regexp.MustCompile(`(?i)(?:key|token|secret|password|passwd|credential|auth)[\s"'=:_-]*$`)
	emailShape       = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}\b`)
	homePrefix       = regexp.MustCompile(`/(?:Users|home)/[^/\s]+`)
)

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
// run of any other length is key material. Anything else is key material when
// it mixes the classes: 40 characters of one case (a hyphenated slug, a
// lowercase path) are ordinary history text, and redacting them would take
// real query words out of the measurement.
func redactToken(s, before string) bool {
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

// credentialWords are the whole words that make a key a credential.
var credentialWords = map[string]bool{
	"key": true, "token": true, "secret": true, "password": true, "passwd": true, "credential": true,
}

// redactColonForm rewrites the value of one colonAssignment match when its key
// holds a credential word as a whole word, and returns the match unchanged
// otherwise.
func redactColonForm(m string) string {
	sm := colonAssignment.FindStringSubmatch(m)
	if sm == nil || !credentialKey(sm[2]) {
		return m
	}
	value := "[redacted]"
	if strings.HasPrefix(sm[4], `"`) {
		value = `"[redacted]"`
	} else if strings.HasPrefix(sm[4], "'") {
		value = "'[redacted]'"
	}
	return sm[1] + sm[2] + sm[3] + ": " + value
}

// credentialKey reports whether a key holds a credential word as a whole word:
// the key split on _ - . and on camelCase humps, so x-api-key, apiKey and
// API_KEY are credentials and tokens_used, passwordless and keyboard are not.
func credentialKey(key string) bool {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(key)
	for i, r := range runes {
		switch {
		case r == '_' || r == '-' || r == '.':
			flush()
		case unicode.IsUpper(r) && i > 0 && unicode.IsLower(runes[i-1]):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	for _, w := range words {
		if credentialWords[w] {
			return true
		}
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
