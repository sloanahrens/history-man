package jev

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"
)

const (
	// tokensPerBillion is the divisor that turns a token count priced at
	// dollars per billion tokens into dollars.
	tokensPerBillion = 1e9

	// maxLedgerLine bounds one ledger line. A real line is a short record; a
	// longer one is a read error, not a record to price.
	maxLedgerLine = 1 << 20
)

// spentToday returns what this package's own calls have cost since now's local
// midnight, priced at usdPerBillion dollars per billion tokens: the input and
// output tokens of the usage-ledger lines whose caller is Caller and whose
// timestamp is at or after that midnight. A ledger that does not exist costs
// nothing (0, nil), and a line that does not parse is skipped, because the
// half-written tail of a concurrent append is not a record; any other read
// error is returned.
func spentToday(ledger string, now time.Time, usdPerBillion float64) (float64, error) {
	f, err := os.Open(ledger)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("jev: usage ledger %s: %w", ledger, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("jev: usage ledger %s: %w", ledger, err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("jev: usage ledger %s is not a regular file", ledger)
	}

	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var tokens int64
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxLedgerLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec LedgerRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		if rec.Caller != Caller || rec.TS.Before(midnight) {
			continue
		}
		tokens += int64(rec.InputTokens) + int64(rec.OutputTokens)
	}
	if err := sc.Err(); err != nil {
		return 0, fmt.Errorf("jev: usage ledger %s: %w", ledger, err)
	}
	return float64(tokens) * usdPerBillion / tokensPerBillion, nil
}
