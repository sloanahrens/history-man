package testdb

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// One stalled container start must not fail a whole package: start retries it
// (hm-n74 — a single 62 s start failed 41 tests behind a sticky error).
func TestRetryRecoversFromEarlierFailures(t *testing.T) {
	calls := 0
	var slept []time.Duration
	err := retry(3, func(d time.Duration) { slept = append(slept, d) }, func(attempt int) error {
		calls++
		if attempt < 3 {
			return errors.New("container not ready")
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("err=%v calls=%d, want nil/3", err, calls)
	}
	if len(slept) != 2 || slept[1] <= slept[0] {
		t.Fatalf("backoff %v, want two growing sleeps", slept)
	}
}

func TestRetryGivesUpWithEveryAttemptRecorded(t *testing.T) {
	calls := 0
	err := retry(3, func(time.Duration) {}, func(attempt int) error {
		calls++
		return errors.New("stalled " + string(rune('0'+attempt)))
	})
	if calls != 3 || err == nil {
		t.Fatalf("calls=%d err=%v, want 3 calls and an error", calls, err)
	}
	for _, want := range []string{"attempt 1", "stalled 1", "attempt 3", "stalled 3"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q: a later sighting needs every attempt's cause", err, want)
		}
	}
}
