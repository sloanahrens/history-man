package gate

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// class namespaces hm's GPU locks among the database's advisory locks
// (store.SyncLock uses a different key).
const class int64 = 0x686d67707500 // "hmgpu\0"

// Key is slot i's advisory lock key; waitingKey marks interactive waiters.
func Key(slot int) int64 { return class + 1 + int64(slot) }

var waitingKey = class

const (
	interactivePoll = 20 * time.Millisecond
	batchPoll       = 250 * time.Millisecond
)

type pg struct {
	pool  *pgxpool.Pool
	slots int
	// after returns the channel a caller waits on before its next attempt; nil
	// is time.After. Polling is the only wait between attempts, so injecting a
	// clock lets a test say when each caller retries instead of sleeping.
	after func(kind Kind, d time.Duration) <-chan time.Time
}

func NewPG(pool *pgxpool.Pool, slots int) Gate { return newPG(pool, slots, nil) }

// NewPGClock is NewPG with the poll clock injected: after is handed the waiting
// caller's kind and the interval it will wait, and returns the channel that
// fires its next attempt. Tests drive the interleaving of callers through it,
// where NewPG waits on the wall clock.
func NewPGClock(pool *pgxpool.Pool, slots int, after func(kind Kind, d time.Duration) <-chan time.Time) Gate {
	return newPG(pool, slots, after)
}

func newPG(pool *pgxpool.Pool, slots int, after func(Kind, time.Duration) <-chan time.Time) Gate {
	if slots <= 0 {
		return Open()
	}
	return pg{pool: pool, slots: slots, after: after}
}

// pollAfter is the channel the caller waits on before it tries again.
func (g pg) pollAfter(kind Kind, d time.Duration) <-chan time.Time {
	if g.after == nil {
		return time.After(d)
	}
	return g.after(kind, d)
}

func (g pg) Acquire(ctx context.Context, kind Kind, by time.Time) (func(), bool, error) {
	conn, err := g.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	bg := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	}
	disposed := false // set once conn is closed and returned here
	handedOff := false
	// dispose closes the connection, which frees every lock it holds: the
	// failure path, where the client must not be reused.
	dispose := func() {
		c, cancel := bg()
		defer cancel()
		conn.Conn().Close(c)
		conn.Release()
		disposed = true
	}
	// On every owning return path: drop the interactive waiting share (so a
	// holder no longer counts as waiting) and, unless the release closure took
	// the connection, give it back to the pool. The success path hands the
	// connection to release, so only the share is dropped there.
	defer func() {
		if disposed {
			return
		}
		c, cancel := bg()
		defer cancel()
		if kind == Interactive {
			conn.Exec(c, `select pg_advisory_unlock_shared($1)`, waitingKey)
		}
		if !handedOff {
			conn.Release()
		}
	}()
	poll := interactivePoll
	if kind == Interactive {
		if _, err := conn.Exec(ctx, `select pg_advisory_lock_shared($1)`, waitingKey); err != nil {
			dispose()
			return nil, false, err
		}
	} else {
		poll = batchPoll
	}
	for {
		slot, err := g.try(ctx, conn, kind)
		if err != nil {
			dispose()
			return nil, false, err
		}
		if slot >= 0 {
			handedOff = true
			return func() {
				c, cancel := bg()
				defer cancel()
				if _, err := conn.Exec(c, `select pg_advisory_unlock($1)`, Key(slot)); err != nil {
					conn.Conn().Close(c)
				}
				conn.Release()
			}, true, nil
		}
		if !time.Now().Add(poll).Before(by) {
			return nil, false, nil
		}
		select {
		case <-ctx.Done():
			return nil, false, nil
		case <-g.pollAfter(kind, poll):
		}
	}
}

// try takes a free slot without waiting; -1 means none. Batch work first
// checks that no interactive caller is waiting (holding waitingKey shared).
func (g pg) try(ctx context.Context, conn *pgxpool.Conn, kind Kind) (int, error) {
	if kind == Batch {
		var free bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, waitingKey).Scan(&free); err != nil {
			return -1, err
		}
		if !free {
			return -1, nil
		}
		if _, err := conn.Exec(ctx, `select pg_advisory_unlock($1)`, waitingKey); err != nil {
			return -1, err
		}
	}
	for i := 0; i < g.slots; i++ {
		var ok bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, Key(i)).Scan(&ok); err != nil {
			return -1, err
		}
		if ok {
			return i, nil
		}
	}
	return -1, nil
}
