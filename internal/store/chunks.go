package store

import (
	"context"
	"fmt"

	"github.com/pgvector/pgvector-go"
)

// ChunkRow is a chunk awaiting an embedding, with its document's title so
// the embedder can give the child its context.
type ChunkRow struct {
	ID    int64
	Title string
	Text  string
}

// ChunksMissingEmbedding returns up to limit live chunks with no embedding
// for model and an id above afterID, in id order. Paging by id means a
// chunk the embedder keeps rejecting is passed over, not refetched forever.
func (s *Store) ChunksMissingEmbedding(ctx context.Context, model string, afterID int64, limit int) ([]ChunkRow, error) {
	rows, err := s.pool.Query(ctx, `
		select c.id, d.title, c.text from chunks c
		join documents d on d.id = c.document_id and d.deleted_at is null
		where c.id > $2
		  and not exists (select 1 from chunk_embeddings e where e.chunk_id = c.id and e.model = $1)
		order by c.id limit $3`, model, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChunkRow
	for rows.Next() {
		var r ChunkRow
		if err := rows.Scan(&r.ID, &r.Title, &r.Text); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PutEmbeddings stores one vector per chunk id for model, all or nothing.
func (s *Store) PutEmbeddings(ctx context.Context, model string, dim int, ids []int64, vecs [][]float32) error {
	if len(ids) != len(vecs) {
		return fmt.Errorf("put embeddings: %d ids but %d vectors", len(ids), len(vecs))
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for i, v := range vecs {
		if len(v) != dim {
			return fmt.Errorf("put embeddings: chunk %d has a %d-dim vector, model %s is %d-dim", ids[i], len(v), model, dim)
		}
	}
	for i, id := range ids {
		if _, err := tx.Exec(ctx, `insert into chunk_embeddings (chunk_id, model, dim, embedding) values ($1,$2,$3,$4)
			on conflict (chunk_id, model) do update set embedding=excluded.embedding, dim=excluded.dim`,
			id, model, dim, pgvector.NewVector(vecs[i])); err != nil {
			return fmt.Errorf("embedding for chunk %d: %w", id, err)
		}
	}
	return tx.Commit(ctx)
}
