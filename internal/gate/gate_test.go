package gate_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sloanahrens/history-man/internal/gate"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func pool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return poolFor(t, testdb.DSN(t))
}

// poolFor builds a pool on dsn. Advisory locks are scoped to their database,
// so a test with a second connection must share one DSN.
func poolFor(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func TestOpenGateAlwaysGrants(t *testing.T) {
	rel, ok, err := gate.Open().Acquire(context.Background(), gate.Interactive, time.Now())
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	rel()
}

func TestSlotsFillAndTimeOut(t *testing.T) {
	g := gate.NewPG(pool(t), 2)
	ctx := context.Background()
	soon := time.Now().Add(2 * time.Second)
	r1, ok1, _ := g.Acquire(ctx, gate.Interactive, soon)
	r2, ok2, _ := g.Acquire(ctx, gate.Interactive, soon)
	if !ok1 || !ok2 {
		t.Fatal("two slots should grant twice")
	}
	start := time.Now()
	_, ok3, err := g.Acquire(ctx, gate.Interactive, time.Now().Add(200*time.Millisecond))
	if ok3 || err != nil || time.Since(start) < 150*time.Millisecond {
		t.Fatalf("third acquire: ok=%v err=%v after %v", ok3, err, time.Since(start))
	}
	r1()
	r3, ok3, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(time.Second))
	if !ok3 {
		t.Fatal("a released slot should grant")
	}
	r2()
	r3()
}

// pollClock is the gate's poll clock under the test's control: a caller that
// finds no slot hands the test the channel its next attempt waits on, so the
// test says which caller retries and when. No ordering rests on a wall-clock
// wait, and the 20 ms / 250 ms poll intervals never enter the test.
type pollClock struct {
	// asks is buffered, so a caller parks on its own channel rather than inside
	// the clock: a test that stops reading cannot wedge a caller.
	asks chan ask
}

type ask struct {
	kind gate.Kind
	fire chan time.Time
}

func newPollClock() *pollClock { return &pollClock{asks: make(chan ask, 8)} }

// after is gate.NewPGClock's clock.
func (c *pollClock) after(kind gate.Kind, _ time.Duration) <-chan time.Time {
	fire := make(chan time.Time, 1)
	c.asks <- ask{kind, fire}
	return fire
}

// fire lets a parked caller make its next attempt.
func (c *pollClock) fire(a ask) { a.fire <- time.Now() }

// callerWait bounds a wait for a caller to reach the state the test drove it to,
// long enough that only a gate which never refuses or never grants a caller runs
// into it.
const callerWait = 10 * time.Second

// parked waits for a caller to have tried and been refused and returns it, so
// the test can let it retry. granted, when not nil, is that caller's own "I have
// the slot" channel: receiving from it means the caller was let in, which is the
// failure the wait exists to catch. A caller of another kind parking, or none
// doing so, is a failed expectation too, not something to sleep past.
func (c *pollClock) parked(t *testing.T, kind gate.Kind, granted <-chan time.Time) ask {
	t.Helper()
	select {
	case a := <-c.asks:
		if a.kind != kind {
			t.Fatalf("%s parked, want the %s", kindName(a.kind), kindName(kind))
		}
		return a
	case <-granted:
		t.Fatalf("the %s took the slot; the test expected it refused", kindName(kind))
	case <-time.After(callerWait):
		t.Fatalf("the %s neither parked nor took a slot", kindName(kind))
	}
	return ask{}
}

func kindName(k gate.Kind) string {
	if k == gate.Interactive {
		return "interactive caller"
	}
	return "batch caller"
}

func TestBatchWaitsForInteractiveWaiters(t *testing.T) {
	p := pool(t)
	clock := newPollClock()
	g := gate.NewPGClock(p, 1, clock.after)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // a caller still parked when the test ends gives up its connection
	hold, ok, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(time.Second))
	if !ok {
		t.Fatal("first acquire")
	}
	waiterDone := make(chan bool)
	waiterHasSlot := make(chan struct{})
	releaseWaiter := make(chan struct{})
	go func() { // an interactive waiter queues behind the holder
		rel, ok, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(3*time.Second))
		if ok {
			close(waiterHasSlot)
			<-releaseWaiter // keep the slot until the batch caller has been refused it
			rel()
		}
		waiterDone <- ok
	}()
	// The waiter parking means it found no slot: it is queued, and the only slot
	// is the holder's.
	waiter := clock.parked(t, gate.Interactive, nil)

	batchGot := make(chan time.Time)
	go func() {
		rel, ok, _ := g.Acquire(ctx, gate.Batch, time.Now().Add(5*time.Second))
		if ok {
			batchGot <- time.Now()
			rel()
		}
	}()
	// The batch caller parking means it tried while the interactive waiter was
	// queued and was refused, so it is already polling when the slot frees.
	batch := clock.parked(t, gate.Batch, nil)

	hold()                                        // the only slot frees
	clock.fire(batch)                             // the batch caller's next attempt lands on it
	batch = clock.parked(t, gate.Batch, batchGot) // refused: the queued waiter goes first

	clock.fire(waiter) // the waiter takes the slot now: it wins it, not the batch
	select {
	case <-waiterHasSlot:
	case a := <-clock.asks: // parked again: it never took the freed slot
		t.Fatalf("the %s parked: the interactive waiter never got the freed slot", kindName(a.kind))
	case <-time.After(callerWait):
		t.Fatal("the interactive waiter neither took the freed slot nor parked")
	}

	close(releaseWaiter)
	if !<-waiterDone {
		t.Fatal("interactive waiter never got the slot")
	}
	clock.fire(batch) // the waiter is done: the batch caller gets the slot
	select {
	case <-batchGot:
	case <-time.After(3 * time.Second):
		t.Fatal("batch never got the slot after the waiter finished")
	}
}

func TestDeadConnectionFreesItsSlot(t *testing.T) {
	dsn := testdb.DSN(t)
	ctx := context.Background()
	holder, err := pgx.Connect(ctx, dsn) // another process holding slot 0
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, gate.Key(0)); err != nil {
		t.Fatal(err)
	}
	g := gate.NewPG(poolFor(t, dsn), 1)
	if _, ok, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(200*time.Millisecond)); ok {
		t.Fatal("slot 0 is held; acquire must time out")
	}
	holder.Close(ctx) // the holder dies: its session and lock go with it
	rel, ok, err := g.Acquire(ctx, gate.Interactive, time.Now().Add(2*time.Second))
	if !ok || err != nil {
		t.Fatalf("slot not freed: %v", err)
	}
	rel()
}

func TestCancelledContextReturnsPromptly(t *testing.T) {
	g := gate.NewPG(pool(t), 1)
	hold, _, _ := g.Acquire(context.Background(), gate.Interactive, time.Now().Add(time.Second))
	defer hold()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, ok, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(10*time.Second))
	if ok || time.Since(start) > time.Second {
		t.Fatalf("ok=%v after %v", ok, time.Since(start))
	}
}
