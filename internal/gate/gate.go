// Package gate bounds how much work runs on the GPU at once. Reranks and
// embed batches take a slot; interactive callers (query, context, related)
// go before batch work (sync, reindex). Slots are Postgres session advisory
// locks, so a process that dies frees its slot with nothing to clean up.
package gate

import (
	"context"
	"time"
)

type Kind int

const (
	Interactive Kind = iota
	Batch
)

type Gate interface {
	// Acquire waits for a slot until by. ok false means the budget ran out
	// (or ctx ended). When ok, release must be called exactly once.
	Acquire(ctx context.Context, kind Kind, by time.Time) (release func(), ok bool, err error)
}

type open struct{}

// Open is a gate that always grants at once: gate.slots 0, and tests.
func Open() Gate { return open{} }

func (open) Acquire(context.Context, Kind, time.Time) (func(), bool, error) {
	return func() {}, true, nil
}
