package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var unsafeIdent = regexp.MustCompile(`[^a-z0-9_]+`)

// Index dimension limits of pgvector 0.8 HNSW: vector up to 2000 dims,
// halfvec up to 4000. Vectors are stored full precision whatever their
// size; only the index and the search cast to halfvec above 2000.
const (
	maxVectorIndexDim  = 2000
	maxHalfvecIndexDim = 4000
)

// vectorType is the pgvector type a dim-dimensional model is indexed and
// searched as, or an error when no HNSW index can hold it.
func vectorType(dim int) (string, error) {
	switch {
	case dim <= 0:
		return "", fmt.Errorf("dimension %d", dim)
	case dim <= maxVectorIndexDim:
		return "vector", nil
	case dim <= maxHalfvecIndexDim:
		return "halfvec", nil
	}
	return "", fmt.Errorf("%d dimensions exceed pgvector's HNSW limit (%d as halfvec); configure the embedder for fewer (Qwen3-Embedding accepts any size from 32)", dim, maxHalfvecIndexDim)
}

// indexName is chunk_embeddings_hnsw_<readable model>_<hash>. The hash keeps
// names distinct for models that sanitise alike ("a:b" vs "a_b"), and the
// readable part is cut so the whole fits Postgres's 63-byte identifiers,
// which would otherwise truncate silently and never match HasIndex.
func indexName(model string) string {
	sum := sha256.Sum256([]byte(model))
	h := hex.EncodeToString(sum[:4])
	readable := strings.Trim(unsafeIdent.ReplaceAllString(strings.ToLower(model), "_"), "_")
	const prefix = "chunk_embeddings_hnsw_"
	if max := 63 - len(prefix) - 1 - len(h); len(readable) > max {
		readable = readable[:max]
	}
	return prefix + readable + "_" + h
}

// HasIndex reports whether model's vector index exists and is valid. A
// concurrent build that failed leaves an invalid index behind; that counts
// as absent so the next EnsureIndex rebuilds it.
func (s *Store) HasIndex(ctx context.Context, model string) (bool, error) {
	var n int
	err := s.pool.QueryRow(ctx, `select count(*) from pg_class c join pg_index i on i.indexrelid = c.oid
		where c.relname = $1 and i.indisvalid`, indexName(model)).Scan(&n)
	return n > 0, err
}

// EnsureIndex builds model's partial HNSW index over dim-dimensional vectors
// if no valid one exists. It builds concurrently so a running sync can keep
// writing embeddings.
func (s *Store) EnsureIndex(ctx context.Context, model string, dim int) (created bool, err error) {
	typ, err := vectorType(dim)
	if err != nil {
		return false, fmt.Errorf("ensure index for %s: %w", model, err)
	}
	// Two reindex runs must not both see "no index": one would drop the
	// other's build in progress. A session lock on a dedicated connection
	// serialises them without a transaction, which CONCURRENTLY forbids.
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	const lockKey = 0x686d696478 // "hmidx"
	if _, err := conn.Exec(ctx, `select pg_advisory_lock($1)`, lockKey); err != nil {
		return false, err
	}
	defer func() {
		if _, err := conn.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock($1)`, lockKey); err != nil {
			conn.Conn().Close(context.WithoutCancel(ctx))
		}
	}()
	ok, err := s.HasIndex(ctx, model)
	if err != nil || ok {
		return false, err
	}
	name := indexName(model)
	// Leftover from a failed concurrent build: invalid, and in the way.
	if _, err := conn.Exec(ctx, `drop index concurrently if exists `+name); err != nil {
		return false, err
	}
	// CREATE INDEX takes no parameters: the name is built from a hash and
	// [a-z0-9_], the type is one of two constants, the dimension is an int,
	// and the model is quoted.
	q := fmt.Sprintf(`create index concurrently %s on chunk_embeddings using hnsw ((embedding::%[2]s(%[3]d)) %[2]s_cosine_ops) where model = %[4]s`,
		name, typ, dim, quoteLiteral(model))
	if _, err := conn.Exec(ctx, q); err != nil {
		return false, fmt.Errorf("create index for %s: %w", model, err)
	}
	return true, nil
}

func quoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// StoredDim is the dimension of model's stored vectors, 0 when it has none.
// One model with two dimensions is an error: no single index can cover it.
func (s *Store) StoredDim(ctx context.Context, model string) (int, error) {
	rows, err := s.pool.Query(ctx, `select distinct dim from chunk_embeddings where model = $1`, model)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var dims []int
	for rows.Next() {
		var d int
		if err := rows.Scan(&d); err != nil {
			return 0, err
		}
		dims = append(dims, d)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	switch len(dims) {
	case 0:
		return 0, nil
	case 1:
		return dims[0], nil
	}
	return 0, fmt.Errorf("model %s has vectors of dimensions %v; delete the stray ones and reindex", model, dims)
}

// EmbeddingCounts is the number of stored vectors per model, tombstoned
// documents included.
func (s *Store) EmbeddingCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `select model, count(*) from chunk_embeddings group by model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var m string
		var n int
		if err := rows.Scan(&m, &n); err != nil {
			return nil, err
		}
		out[m] = n
	}
	return out, rows.Err()
}

// ChunkCount is the number of chunks of live documents.
func (s *Store) ChunkCount(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `select count(*) from chunks c join documents d on d.id=c.document_id where d.deleted_at is null`).Scan(&n)
	return n, err
}

// StaleChunks counts live chunks with no vector for model — the same set
// ChunksMissingEmbedding pages through.
func (s *Store) StaleChunks(ctx context.Context, model string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `select count(*) from chunks c
		join documents d on d.id = c.document_id and d.deleted_at is null
		where not exists (select 1 from chunk_embeddings e where e.chunk_id = c.id and e.model = $1)`, model).Scan(&n)
	return n, err
}

// OldestUnembedded is when the oldest live chunk with no vector for model
// was written; ok false when none is pending. Its age is the loud signal
// that the embedder is down, or sync is starved by queries.
func (s *Store) OldestUnembedded(ctx context.Context, model string) (time.Time, bool, error) {
	var t *time.Time
	err := s.pool.QueryRow(ctx, `select min(c.created_at) from chunks c
		join documents d on d.id = c.document_id and d.deleted_at is null
		where not exists (select 1 from chunk_embeddings e where e.chunk_id = c.id and e.model = $1)`, model).Scan(&t)
	if err != nil || t == nil {
		return time.Time{}, false, err
	}
	return *t, true, nil
}

// HasEmbeddings reports whether any vector is stored for model.
func (s *Store) HasEmbeddings(ctx context.Context, model string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `select exists (select 1 from chunk_embeddings where model = $1)`, model).Scan(&ok)
	return ok, err
}
