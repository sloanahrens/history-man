package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Cursor is one (source, rig)'s sync position: the listed update time of
// every id the last run stored, the ids whose fetch failed (retried next
// run, reported by status), and when the run finished.
type Cursor struct {
	IDs      map[string]time.Time `json:"ids"`
	Failed   []string             `json:"failed,omitempty"`
	Pipeline string               `json:"pipeline,omitempty"` // sync.PipelineVersion that wrote it, plus "."+Version() for a versioned source
	RanAt    time.Time            `json:"-"`
}

// GetCursor returns the stored cursor, or an empty one when none exists.
func (s *Store) GetCursor(ctx context.Context, source, rig string) (Cursor, error) {
	var raw []byte
	var ranAt time.Time
	err := s.pool.QueryRow(ctx, `select cursor, ran_at from sync_cursors where source=$1 and rig=$2`, source, rig).Scan(&raw, &ranAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Cursor{IDs: map[string]time.Time{}}, nil
	}
	if err != nil {
		return Cursor{}, err
	}
	var c Cursor
	if err := json.Unmarshal(raw, &c); err != nil {
		return Cursor{}, err
	}
	if c.IDs == nil {
		c.IDs = map[string]time.Time{}
	}
	c.RanAt = ranAt
	return c, nil
}

func (s *Store) PutCursor(ctx context.Context, source, rig string, c Cursor) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `insert into sync_cursors (source, rig, cursor, ran_at) values ($1,$2,$3,$4)
		on conflict (source, rig) do update set cursor=excluded.cursor, ran_at=excluded.ran_at`, source, rig, raw, c.RanAt)
	return err
}

// RecordAttempt stores the outcome of a sync of (source, rig); an empty
// errText means it succeeded.
func (s *Store) RecordAttempt(ctx context.Context, source, rig string, at time.Time, errText string) error {
	var e *string
	if errText != "" {
		e = &errText
	}
	_, err := s.pool.Exec(ctx, `insert into sync_attempts (source, rig, attempted_at, error) values ($1,$2,$3,$4)
		on conflict (source, rig) do update set attempted_at=excluded.attempted_at, error=excluded.error`, source, rig, at, e)
	return err
}
