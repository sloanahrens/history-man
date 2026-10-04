package store

import (
	"context"
	"time"
)

// QueryLogRow is one interactive call (query, context, related): what was
// asked, by whom, how it ended and where the time went.
type QueryLogRow struct {
	Command, Caller, Query, Outcome string
	GateWait, Embed, Search, Rerank time.Duration
	Total                           time.Duration
	Hits                            int
}

// QueryStats summarises calls since a time: how many, how they ended, their
// wall-time percentiles and how many each caller made.
type QueryStats struct {
	N, Degraded, Busy int
	P50, P95          time.Duration
	ByCaller          map[string]int
}

func ms(d time.Duration) int64 { return d.Milliseconds() }

// LogQuery writes one row. Stages the call did not time are stored as 0.
func (s *Store) LogQuery(ctx context.Context, r QueryLogRow) error {
	_, err := s.pool.Exec(ctx, `insert into query_log
		(command, caller, query, outcome, gate_wait_ms, embed_ms, search_ms, rerank_ms, total_ms, hits)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		r.Command, r.Caller, r.Query, r.Outcome, ms(r.GateWait), ms(r.Embed), ms(r.Search), ms(r.Rerank), ms(r.Total), r.Hits)
	return err
}

// QueryStats summarises calls since a time: count, outcomes, wall-time
// percentiles and calls per caller. A caller that has never asked is absent
// from ByCaller rather than zero.
func (s *Store) QueryStats(ctx context.Context, since time.Time) (QueryStats, error) {
	st := QueryStats{ByCaller: map[string]int{}}
	var p50, p95 *float64
	if err := s.pool.QueryRow(ctx, `select count(*),
			count(*) filter (where outcome = 'degraded'),
			count(*) filter (where outcome = 'busy'),
			percentile_cont(0.5) within group (order by total_ms),
			percentile_cont(0.95) within group (order by total_ms)
		from query_log where at >= $1`, since).Scan(&st.N, &st.Degraded, &st.Busy, &p50, &p95); err != nil {
		return st, err
	}
	if p50 != nil {
		st.P50 = time.Duration(*p50) * time.Millisecond
	}
	if p95 != nil {
		st.P95 = time.Duration(*p95) * time.Millisecond
	}
	rows, err := s.pool.Query(ctx, `select caller, count(*) from query_log where at >= $1 group by caller`, since)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		var n int
		if err := rows.Scan(&c, &n); err != nil {
			return st, err
		}
		st.ByCaller[c] = n
	}
	return st, rows.Err()
}

// RerankP50 is the median rerank time over the last `last` full-path calls,
// and how many calls it is over. Deadlines budget the gate wait with it.
func (s *Store) RerankP50(ctx context.Context, last int) (time.Duration, int, error) {
	var p *float64
	var n int
	err := s.pool.QueryRow(ctx, `select percentile_cont(0.5) within group (order by rerank_ms), count(*)
		from (select rerank_ms from query_log where outcome = 'full' and rerank_ms is not null
		      order by id desc limit $1) r`, last).Scan(&p, &n)
	if err != nil || p == nil {
		return 0, n, err
	}
	return time.Duration(*p) * time.Millisecond, n, nil
}

// PurgeQueryLog deletes rows older than before (sync keeps 30 days) and
// reports how many it deleted.
func (s *Store) PurgeQueryLog(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `delete from query_log where at < $1`, before)
	return tag.RowsAffected(), err
}
