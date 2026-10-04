package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
	"unicode/utf8"

	"github.com/sloanahrens/history-man/internal/query"
	"github.com/sloanahrens/history-man/internal/store"
)

// logQuery writes the call's query_log row. Best-effort: a failed insert
// warns and changes neither output nor exit code, so a query that answered
// is never failed by its own bookkeeping.
func logQuery(ctx context.Context, s *store.Store, command, caller, text string, tr *query.Trace, start time.Time, hits int, err error) {
	row := store.QueryLogRow{Command: command, Caller: caller, Query: text, Total: time.Since(start), Hits: hits}
	if tr != nil {
		row.GateWait, row.Embed, row.Search, row.Rerank, row.Outcome = tr.GateWait, tr.Embed, tr.Search, tr.Rerank, tr.Outcome
	}
	switch {
	case errors.Is(err, query.ErrBusy):
		row.Outcome = query.OutcomeBusy
	case err != nil:
		row.Outcome = query.OutcomeError
	case row.Outcome == "":
		row.Outcome = query.OutcomeFull
	}
	row.Query = capUTF8(row.Query, 500)
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if e := s.LogQuery(bg, row); e != nil {
		fmt.Fprintf(os.Stderr, "hm: query_log: %v\n", e)
	}
}

// capUTF8 cuts s to at most n bytes at a rune boundary. A cut mid-rune
// leaves invalid UTF-8, which Postgres rejects for a text parameter —
// losing the row for exactly the long queries (hm context) worth logging.
func capUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 {
		if r, size := utf8.DecodeLastRuneInString(s); r != utf8.RuneError || size > 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

// callerDefault is the --caller flag's default: $HM_CALLER, so a caller
// identifies itself once in the environment.
func callerDefault() string { return os.Getenv("HM_CALLER") }
