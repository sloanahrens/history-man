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

func TestBatchWaitsForInteractiveWaiters(t *testing.T) {
	p := pool(t)
	g := gate.NewPG(p, 1)
	ctx := context.Background()
	hold, ok, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(time.Second))
	if !ok {
		t.Fatal("first acquire")
	}
	waiterDone := make(chan bool)
	go func() { // an interactive waiter queues behind the holder
		rel, ok, _ := g.Acquire(ctx, gate.Interactive, time.Now().Add(3*time.Second))
		if ok {
			time.Sleep(300 * time.Millisecond)
			rel()
		}
		waiterDone <- ok
	}()
	time.Sleep(100 * time.Millisecond)
	batchGot := make(chan time.Time)
	go func() {
		rel, ok, _ := g.Acquire(ctx, gate.Batch, time.Now().Add(5*time.Second))
		if ok {
			batchGot <- time.Now()
			rel()
		}
	}()
	time.Sleep(200 * time.Millisecond)
	hold() // the slot frees: the interactive waiter must win it, not the batch
	if !<-waiterDone {
		t.Fatal("interactive waiter never got the slot")
	}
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
