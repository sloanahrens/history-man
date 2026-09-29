package cli

import (
	"strings"
	"testing"
)

func TestUpAndDownAreRegistered(t *testing.T) {
	for _, name := range []string{"up", "down"} {
		if _, ok := commands[name]; !ok {
			t.Fatalf("command %q not registered", name)
		}
	}
}

func TestRedactHidesThePassword(t *testing.T) {
	got := redact("postgres://hm:s3cret@localhost:5433/hm")
	if strings.Contains(got, "s3cret") || !strings.Contains(got, "localhost:5433") {
		t.Fatalf("redact = %q", got)
	}
}
