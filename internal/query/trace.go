package query

import (
	"errors"
	"time"
)

// Outcomes a traced call can report; they are stored in query_log and read
// by hm status.
const (
	OutcomeFull     = "full"
	OutcomeDegraded = "degraded"
	OutcomeBusy     = "busy"
	OutcomeError    = "error"
)

// ErrBusy is returned when the call's deadline passed before the query
// could be embedded: there was no time left to answer at all.
var ErrBusy = errors.New("busy: deadline passed before the query could be embedded")

// Trace collects where one call's time went. hm context runs several
// queries, so stages add up; the outcome is the worst seen (busy > degraded
// > full). A nil *Trace records nothing.
type Trace struct {
	GateWait, Embed, Search, Rerank time.Duration
	Outcome                         string
}

type stage int

const (
	stageGateWait stage = iota
	stageEmbed
	stageSearch
	stageRerank
)

// add records time since `since` against a stage; a nil Trace records nothing.
func (t *Trace) add(s stage, since time.Time) {
	if t == nil {
		return
	}
	d := time.Since(since)
	switch s {
	case stageGateWait:
		t.GateWait += d
	case stageEmbed:
		t.Embed += d
	case stageSearch:
		t.Search += d
	case stageRerank:
		t.Rerank += d
	}
}

// outcome records o as the call's outcome when it is worse than what the
// trace already holds; a nil Trace records nothing.
func (t *Trace) outcome(o string) {
	if t == nil {
		return
	}
	rank := map[string]int{"": 0, OutcomeFull: 1, OutcomeDegraded: 2, OutcomeBusy: 3}
	if rank[o] > rank[t.Outcome] {
		t.Outcome = o
	}
}
