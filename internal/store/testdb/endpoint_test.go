package testdb

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Docker can publish a container's port mapping a moment after postgres logs
// readiness, so the DSN read waits for the mapping instead of failing once
// (hm-1td: internal/eval failed with port "5432/tcp" not found).
func TestAwaitEndpointRetriesUntilTheMappingAppears(t *testing.T) {
	calls := 0
	endpoint, err := awaitEndpoint(context.Background(), time.Second, time.Millisecond, func(context.Context) (string, error) {
		calls++
		if calls < 3 {
			return "", errors.New(`port "5432/tcp" not found`)
		}
		return "localhost:5432", nil
	})
	if err != nil || endpoint != "localhost:5432" || calls != 3 {
		t.Fatalf("endpoint=%q calls=%d err=%v, want the third read's endpoint", endpoint, calls, err)
	}
}

// A mapping that never appears fails the start with the deadline and the last
// cause, instead of surfacing later from whichever test asked for a database.
func TestAwaitEndpointGivesUpWithTheDeadlineAndLastCause(t *testing.T) {
	calls := 0
	_, err := awaitEndpoint(context.Background(), 20*time.Millisecond, time.Millisecond, func(context.Context) (string, error) {
		calls++
		return "", errors.New(`port "5432/tcp" not found`)
	})
	if err == nil || calls < 2 {
		t.Fatalf("calls=%d err=%v, want several reads and an error", calls, err)
	}
	for _, want := range []string{`port "5432/tcp" not found`, "20ms"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
}

// An empty endpoint is not a published mapping, and must not be returned as one.
func TestAwaitEndpointRejectsAnEmptyEndpoint(t *testing.T) {
	_, err := awaitEndpoint(context.Background(), 20*time.Millisecond, time.Millisecond, func(context.Context) (string, error) {
		return "", nil
	})
	if err == nil || !strings.Contains(err.Error(), "empty endpoint") {
		t.Fatalf("err=%v, want an empty-endpoint error", err)
	}
}
