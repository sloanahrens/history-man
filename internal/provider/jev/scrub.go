package jev

import "regexp"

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
//   - key material: a base64-like run of 40 or more characters that mixes
//     upper case, lower case and digits. A single-case path, slug or
//     identifier and a bare 40 or 64 character hex string (a commit id) are
//     kept: redacting any of them would bias the measurement the switch exists
//     for;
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
	s = longToken.ReplaceAllStringFunc(s, func(m string) string {
		if !redactToken(m) {
			return m
		}
		return "[redacted token]"
	})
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
	emailShape = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}\b`)
	homePrefix = regexp.MustCompile(`/(?:Users|home)/[^/\s]+`)
)

// redactToken reports whether a longToken match is key material rather than a
// path, a slug, an identifier or a commit id. Key material mixes the classes:
// 40 characters of one case (a hyphenated slug, a lowercase path) or of hex (a
// commit id) are ordinary history text, and redacting them would take real
// query words out of the measurement. A secret of one case is left to the rules
// above, which see it where it is named.
func redactToken(s string) bool {
	if commitID(s) {
		return false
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
