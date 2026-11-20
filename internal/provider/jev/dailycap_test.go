package jev

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ledgerZone is east of UTC, so ledgerNow is still the previous day in UTC:
// a filter that counts from UTC midnight instead of the local one keeps the
// yesterday line or drops the today lines, and a case below turns red.
var ledgerZone = time.FixedZone("UTC+5", 5*60*60)

// ledgerNow is 03:00 on 2026-11-20 in ledgerZone; its local midnight is
// 2026-11-19T19:00Z.
var ledgerNow = time.Date(2026, 11, 20, 3, 0, 0, 0, ledgerZone)

// Ledger lines in the shape gastown and this package write: the timestamp is
// UTC, and the token counts are chosen so that $2 per billion tokens turns
// 3e8 tokens into $0.60 and 2e8 into $0.40.
const (
	lineBroken    = "not a ledger record"
	lineToday     = `{"ts":"2026-11-19T20:00:00Z","caller":"hm-rerank","model":"jev-1.13.0","input_tokens":200000000,"output_tokens":100000000}`
	lineMidnight  = `{"ts":"2026-11-19T19:00:00Z","caller":"hm-rerank","model":"jev-1.13.0","input_tokens":200000000,"output_tokens":100000000}`
	lineLater     = `{"ts":"2026-11-19T21:00:00Z","caller":"hm-rerank","model":"jev-1.13.0","input_tokens":100000000,"output_tokens":100000000}`
	lineYesterday = `{"ts":"2026-11-19T18:00:00Z","caller":"hm-rerank","model":"jev-1.13.0","input_tokens":500000000,"output_tokens":0}`
	lineOther     = `{"ts":"2026-11-19T21:00:00Z","caller":"gt-estimator","model":"jev-1.13.0","input_tokens":1000000000,"output_tokens":0}`
)

func TestSpentToday(t *testing.T) {
	const usdPerBillion = 2.0
	cases := []struct {
		name    string
		lines   []string
		missing bool // leave the ledger unwritten
		dir     bool // pass a directory as the ledger path
		want    float64
		wantErr bool
	}{
		{name: "counts its own spend today", lines: []string{lineToday}, want: 0.6},
		{name: "skips a line stamped yesterday", lines: []string{lineYesterday}, want: 0},
		{name: "skips another caller today", lines: []string{lineOther}, want: 0},
		{name: "counts a line stamped at local midnight", lines: []string{lineMidnight}, want: 0.6},
		{name: "adds every line it counts", lines: []string{lineToday, lineLater}, want: 1.0},
		{name: "skips a line that does not parse", lines: []string{lineBroken, lineToday}, want: 0.6},
		{name: "a missing ledger costs nothing", missing: true, want: 0},
		{name: "a ledger path that is a directory is an error", dir: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "usage.jsonl")
			switch {
			case tc.dir:
				path = dir
			case tc.missing:
			default:
				body := strings.Join(tc.lines, "\n") + "\n"
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			got, err := spentToday(path, ledgerNow, usdPerBillion)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("spentToday(%s) = %v, nil; want an error", path, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("spentToday(%s): %v", path, err)
			}
			if math.Abs(got-tc.want) > 1e-9 {
				t.Errorf("spentToday(%s) = %v dollars, want %v", path, got, tc.want)
			}
		})
	}
}
