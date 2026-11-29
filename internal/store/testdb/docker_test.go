package testdb

import (
	"errors"
	"strings"
	"testing"
)

// In CI a missing Docker must fail the database tests, not skip them: a
// runner that lost Docker would otherwise pass the gate with every test
// skipped. Outside CI the skip is what a machine without Docker wants.
func TestDockerProbe(t *testing.T) {
	probeErr := errors.New("cannot connect to the Docker daemon")
	tests := []struct {
		name     string
		probe    error
		env      map[string]string
		wantSkip bool
	}{
		{"failing probe in CI fails", probeErr, map[string]string{"GITHUB_ACTIONS": "true"}, false},
		{"failing probe with the variable unset skips", probeErr, nil, true},
		{"failing probe with the variable empty skips", probeErr, map[string]string{"GITHUB_ACTIONS": ""}, true},
		{"failing probe with another value skips", probeErr, map[string]string{"GITHUB_ACTIONS": "false"}, true},
		{"succeeding probe in CI passes", nil, map[string]string{"GITHUB_ACTIONS": "true"}, false},
		{"succeeding probe outside CI passes", nil, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookup := func(key string) string { return tt.env[key] }
			err := dockerProbeErr(tt.probe, lookup)
			if tt.probe == nil {
				if err != nil {
					t.Fatalf("err=%v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("err=nil, want an error")
			}
			if tt.wantSkip {
				skip, ok := err.(errSkip)
				if !ok {
					t.Fatalf("err=%T, want the skip error", err)
				}
				if !strings.Contains(skip.Error(), "docker unavailable") || !strings.Contains(skip.Error(), probeErr.Error()) {
					t.Fatalf("skip error %q lacks the Docker cause", err)
				}
				return
			}
			if _, ok := err.(errSkip); ok {
				t.Fatalf("err=%v is the skip error, so CI would pass with every test skipped", err)
			}
			for _, want := range []string{"container engine unavailable", "CI does not skip", probeErr.Error()} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q lacks %q", err, want)
				}
			}
			if !errors.Is(err, probeErr) {
				t.Fatalf("error %q does not carry the probe's error", err)
			}
		})
	}
}
