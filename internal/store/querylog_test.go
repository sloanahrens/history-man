package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func TestQueryLogStatsAndPurge(t *testing.T) {
	s := testdb.New(t)
	ctx := context.Background()
	for i, r := range []store.QueryLogRow{
		{Command: "query", Caller: "om", Query: "a", Outcome: "full", Rerank: 800 * time.Millisecond, Total: 1000 * time.Millisecond, Hits: 6},
		{Command: "query", Caller: "polecat", Query: "b", Outcome: "full", Rerank: 1200 * time.Millisecond, Total: 2000 * time.Millisecond, Hits: 6},
		{Command: "context", Caller: "om", Query: "c", Outcome: "degraded", Total: 300 * time.Millisecond, Hits: 6},
		{Command: "query", Query: "d", Outcome: "busy", Total: 5000 * time.Millisecond},
	} {
		if err := s.LogQuery(ctx, r); err != nil {
			t.Fatalf("row %d: %v", i, err)
		}
	}
	st, err := s.QueryStats(ctx, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if st.N != 4 || st.Degraded != 1 || st.Busy != 1 || st.ByCaller["om"] != 2 || st.ByCaller[""] != 1 {
		t.Fatalf("%+v", st)
	}
	if st.P95 < 2*time.Second || st.P50 <= 0 {
		t.Fatalf("percentiles %+v", st)
	}
	p50, n, err := s.RerankP50(ctx, 50)
	if err != nil || n != 2 || p50 != time.Second {
		t.Fatalf("rerank p50 %v over %d rows: %v", p50, n, err)
	}
	gone, err := s.PurgeQueryLog(ctx, time.Now().Add(time.Minute))
	if err != nil || gone != 4 {
		t.Fatalf("purged %d: %v", gone, err)
	}
}
