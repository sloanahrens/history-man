package jev

import (
	"strings"
	"testing"
)

// TestHexRunsAreJudgedByLengthAndContext pins the hex rule: exactly 40 or 64
// hex digits is a commit id and is kept unless a credential word directly
// precedes it; hex of any other length from 41 up is key material (a 48 or 128
// digit key) whatever its case.
func TestHexRunsAreJudgedByLengthAndContext(t *testing.T) {
	t.Parallel()
	hex := func(n int, digits string) string { return strings.Repeat(digits, n/len(digits)+1)[:n] }
	commit40 := hex(40, "0123456789abcdef")
	commit64 := hex(64, "0123456789abcdef")
	key48 := hex(48, "0123456789abcdef")
	key128 := hex(128, "fedcba9876543210")
	upper44 := strings.ToUpper(hex(44, "0123456789abcdef"))

	for _, c := range []struct{ name, in, want string }{
		{"a commit id in prose is kept", "fixed in commit " + commit40 + " last week", "fixed in commit " + commit40 + " last week"},
		{"a 64 digit id is kept", "tree " + commit64, "tree " + commit64},
		{"the word key later in the sentence does not matter", "commit " + commit40 + " changed the key rotation", "commit " + commit40 + " changed the key rotation"},
		{"a credential word and a colon before a 40 digit hex redacts it as a colon form", "api key: " + commit40, "api key: [redacted]"},
		{"a token word with an equals sign before a 64 digit hex redacts it", "token=" + commit64, "token=[redacted]"},
		{"a secret word before a 64 digit hex redacts it", "the secret " + commit64, "the secret [redacted token]"},
		{"48 hex digits are key material", "id " + key48, "id [redacted token]"},
		{"128 hex digits are key material", "digest " + key128, "digest [redacted token]"},
		{"upper case hex of 44 digits is key material", "id " + upper44, "id [redacted token]"},
	} {
		if got := Scrub(c.in); got != c.want {
			t.Errorf("%s:\n got  %q\n want %q", c.name, got, c.want)
		}
	}
}

// TestColonFormsRedactTheValue pins the colon rule: JSON, YAML and a header
// whose key holds a credential word as a whole word lose their value and keep
// their key, and look-alike keys keep theirs.
func TestColonFormsRedactTheValue(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, in, want string }{
		{"json password", `{"password": "hunter2hunter2"}`, `{"password": "[redacted]"}`},
		{"json api_key", `{"api_key": "abcdefghijklmnopqrstuvwxyz012345"}`, `{"api_key": "[redacted]"}`},
		{"json camel case key", `{"apiKey": "abcdefghijklmnopqrstuvwxyz012345"}`, `{"apiKey": "[redacted]"}`},
		{"yaml password", "password: hunter2hunter2\nname: demo", "password: [redacted]\nname: demo"},
		{"header x-api-key", "X-Api-Key: abcdefghijklmnopqrstuvwxyz012345", "X-Api-Key: [redacted]"},
		{"single quoted value", "token: 'abc123'", "token: '[redacted]'"},
		{"tokens_used is not a credential", "tokens_used: 1200", "tokens_used: 1200"},
		{"passwordless is not a credential", "passwordless: true", "passwordless: true"},
		{"keyboard is not a credential", "keyboard: us", "keyboard: us"},
		{"author is not a credential", "author: someone", "author: someone"},
		{"max_tokens is not a credential", "max_tokens: 4096", "max_tokens: 4096"},
	} {
		if got := Scrub(c.in); got != c.want {
			t.Errorf("%s:\n got  %q\n want %q", c.name, got, c.want)
		}
	}
}
