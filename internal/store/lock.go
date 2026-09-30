package store

import (
	"context"
	"time"
)

// SyncLock serialises writers of documents and vectors (hm sync, hm
// reindex): two at once fetch and embed the same work twice.
const SyncLock int64 = 0x686d73796e63 // "hmsync"

// TryLock takes the session-level advisory lock key on a connection of its
// own, without waiting. ok false means another session holds it. release
// unlocks and returns the connection; a connection that fails to unlock is
// closed rather than returned to the pool still holding the lock.
func (s *Store) TryLock(ctx context.Context, key int64) (release func(), ok bool, err error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil {
		conn.Release()
		return nil, false, err
	}
	if !ok {
		conn.Release()
		return nil, false, nil
	}
	return func() {
		// Bounded: closing the connection also frees the lock.
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(bg, `select pg_advisory_unlock($1)`, key); err != nil {
			conn.Conn().Close(bg)
		}
		conn.Release()
	}, true, nil
}
