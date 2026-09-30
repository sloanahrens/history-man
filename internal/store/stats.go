package store

import (
	"context"
	"time"
)

// SourceStat is what the store knows about one (source, rig): its document
// counts, its last successful sync and the ids whose fetch failed in it,
// and its latest attempt, successful or not.
type SourceStat struct {
	Source, Rig  string
	Documents    int
	Tombstones   int
	RanAt        *time.Time // nil until a sync of this (source, rig) succeeds
	FetchFailed  int
	AttemptedAt  *time.Time // latest attempt, success or not; nil if never tried
	AttemptError string     // the latest attempt's error; empty when it succeeded
}

// sourceOfKind maps a document kind to the source that ingests it.
var sourceOfKind = map[string]string{"bead": "beads", "doc": "docs", "commit": "commits", "verdict": "verdicts"}

// SourceStats returns one SourceStat per (source, rig) that has a cursor or
// documents, keyed by source+"/"+rig.
func (s *Store) SourceStats(ctx context.Context) (map[string]*SourceStat, error) {
	out := map[string]*SourceStat{}
	get := func(src, rig string) *SourceStat {
		k := src + "/" + rig
		if out[k] == nil {
			out[k] = &SourceStat{Source: src, Rig: rig}
		}
		return out[k]
	}
	rows, err := s.pool.Query(ctx, `select source, rig, ran_at, coalesce(jsonb_array_length(cursor->'failed'), 0) from sync_cursors`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var src, rig string
		var ran time.Time
		var failed int
		if err := rows.Scan(&src, &rig, &ran, &failed); err != nil {
			rows.Close()
			return nil, err
		}
		st := get(src, rig)
		st.RanAt, st.FetchFailed = &ran, failed
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.pool.Query(ctx, `select source, rig, attempted_at, coalesce(error, '') from sync_attempts`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var src, rig, e string
		var at time.Time
		if err := rows.Scan(&src, &rig, &at, &e); err != nil {
			rows.Close()
			return nil, err
		}
		st := get(src, rig)
		st.AttemptedAt, st.AttemptError = &at, e
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.pool.Query(ctx, `select kind, rig,
		count(*) filter (where deleted_at is null), count(*) filter (where deleted_at is not null)
		from documents group by kind, rig`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, rig string
		var live, dead int
		if err := rows.Scan(&kind, &rig, &live, &dead); err != nil {
			return nil, err
		}
		src, ok := sourceOfKind[kind]
		if !ok {
			src = kind // M2 kinds report under their own name until they have a source
		}
		st := get(src, rig)
		st.Documents, st.Tombstones = live, dead
	}
	return out, rows.Err()
}

// LatestSchemaVersion is the highest migration embedded in this binary.
func LatestSchemaVersion() (int, error) {
	all, err := pendingMigrations(migrations, 0)
	if err != nil || len(all) == 0 {
		return 0, err
	}
	return all[len(all)-1].version, nil
}
