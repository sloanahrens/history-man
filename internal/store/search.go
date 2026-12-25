package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/pgvector/pgvector-go"

	"github.com/sloanahrens/history-man/internal/model"
)

// Scored is one candidate chunk from a retriever.
type Scored struct {
	ChunkID, DocID int64
	Score          float64
}

// where compiles a Filter into one SQL predicate over documents d: fields
// AND together, repeated values OR within a field. Args are numbered from
// $n.
func where(f model.Filter, n int) (string, []any) {
	var conds []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf(cond, len(args)+n-1))
	}
	if !f.IncludeDeleted {
		conds = append(conds, "d.deleted_at is null")
	}
	if len(f.Rigs) > 0 {
		add("d.rig = any($%d)", f.Rigs)
	}
	if len(f.DocRigs) > 0 {
		add("(d.kind <> 'doc' or d.rig = any($%d))", f.DocRigs)
	}
	if len(f.Kinds) > 0 {
		add("d.kind = any($%d)", f.Kinds)
	}
	if len(f.Statuses) > 0 {
		add("d.metadata->>'status' = any($%d)", f.Statuses)
	}
	if len(f.Types) > 0 {
		add("d.metadata->>'type' = any($%d)", f.Types)
	}
	if len(f.Labels) > 0 {
		add("d.metadata->'labels' ?| $%d", f.Labels)
	}
	if len(f.Paths) > 0 {
		add("d.metadata->'paths' ?| $%d", f.Paths)
	}
	if len(f.Beads) > 0 {
		add("d.metadata->'beads' ?| $%d", f.Beads)
	}
	if len(f.ExcludePatchIDs) > 0 {
		// coalesce: a document with no patch id must pass, and NULL <> all(…)
		// is NULL, which would drop it.
		add("coalesce(d.metadata->>'patch_id', '') <> all($%d)", f.ExcludePatchIDs)
	}
	if f.Priority != nil {
		add("(d.metadata->>'priority')::int = $%d", *f.Priority)
	}
	if f.Since != nil {
		add("(d.metadata->>'updated_at')::timestamptz >= $%d", *f.Since)
	}
	if f.Until != nil {
		add("(d.metadata->>'updated_at')::timestamptz <= $%d", *f.Until)
	}
	if len(conds) == 0 {
		return "true", args
	}
	return strings.Join(conds, " and "), args
}

func scan(rows pgx.Rows) ([]Scored, error) {
	defer rows.Close()
	var out []Scored
	for rows.Next() {
		var s Scored
		if err := rows.Scan(&s.ChunkID, &s.DocID, &s.Score); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// vectorQuery is VectorTopK's SQL. The model is inlined as a quoted literal
// rather than bound: pgx prepares statements, and a generic plan cannot
// prove the partial index predicate `where model = '<literal>'` against a
// parameter. The cast to <typ>(dim) matches the index expression exactly
// (see EnsureIndex), and the query vector is cast to the same type.
func vectorQuery(mdl, typ string, dim int, cond string) string {
	return fmt.Sprintf(`with nearest as materialized (
		select c.id as cid, d.id as did, e.embedding::%[4]s(%[1]d) <=> $1::%[4]s(%[1]d) as dist
		from chunk_embeddings e join chunks c on c.id = e.chunk_id join documents d on d.id = c.document_id
		where e.model = %[2]s and %[3]s
		order by e.embedding::%[4]s(%[1]d) <=> $1::%[4]s(%[1]d) limit $2)
	select cid, did, 1 - dist from nearest order by dist, cid`, dim, quoteLiteral(mdl), cond, typ)
}

// efSearch is the HNSW search breadth, pgvector's maximum. The default of 40
// is below hm's 60 candidates: on the live 2560-d index it kept 0.964 of the
// exact top 60 on average and 0.717 at worst, and one golden answer at exact
// rank 38 appeared only from ef_search 1000. That costs ~30 ms against ~10 ms
// at 40 and ~290 ms for an exact scan; the reranker costs ~500 ms. It must
// stay well above query.Candidates, or the recall loss comes back silently.
const efSearch = 1000

// VectorTopK returns the k chunks nearest vec for model that pass f.
//
// HNSW yields a fixed candidate set (ef_search) and filters after, so a
// selective filter could leave few or none; iterative scan keeps walking
// the graph until k rows pass. relaxed_order lets results arrive slightly
// out of order, which the materialized CTE's outer sort puts right.
func (s *Store) VectorTopK(ctx context.Context, mdl string, vec []float32, f model.Filter, k int) ([]Scored, error) {
	typ, err := vectorType(len(vec))
	if err != nil {
		return nil, err
	}
	cond, args := where(f, 3)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local hnsw.iterative_scan = relaxed_order`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`set local hnsw.ef_search = %d`, efSearch)); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, vectorQuery(mdl, typ, len(vec), cond), append([]any{pgvector.NewVector(vec), k}, args...)...)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

// TextTopK returns the k chunks that best match text in full-text search
// and pass f. Any of the text's words may match: queries are questions and
// hm context's text is a whole change, so demanding every word matched
// nothing for 46 of 63 golden queries. Hyphenated words stay phrases. The
// OR is a text rewrite of plainto_tsquery's output, which only ever joins
// quoted lexemes (or <-> phrases) with ' & ', so the replace cannot touch a
// lexeme; websearch_to_tsquery's '!' negation would have become OR NOT.
// ts_rank_cd's normalization 1 divides by log length, so a long doc's many
// incidental matches do not outrank a short one's few: the expected answer
// reached the top 60 for 47 of 65 golden answers, against 41 unnormalized
// and 12 with every word required.
func (s *Store) TextTopK(ctx context.Context, text string, f model.Filter, k int) ([]Scored, error) {
	cond, args := where(f, 3)
	q := fmt.Sprintf(`select c.id, d.id, ts_rank_cd(c.tsv, x.q, 1) as score
		from chunks c join documents d on d.id = c.document_id,
			(select replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery as q) x
		where c.tsv @@ x.q and %s order by score desc, c.id limit $2`, cond)
	rows, err := s.pool.Query(ctx, q, append([]any{text, k}, args...)...)
	if err != nil {
		return nil, err
	}
	return scan(rows)
}

// LoadHits loads the document and child behind each chunk id. Body is the
// whole parent; the caller windows it. Unreadable provenance is an error:
// a hit without its pointer back to the source is not a result.
func (s *Store) LoadHits(ctx context.Context, chunkIDs []int64) (map[int64]model.Hit, error) {
	rows, err := s.pool.Query(ctx, `select c.id, d.id, d.kind, d.rig, d.source_id, d.title, d.body, d.provenance, c.provenance, c.text
		from chunks c join documents d on d.id = c.document_id where c.id = any($1)`, chunkIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]model.Hit{}
	for rows.Next() {
		var h model.Hit
		var cid, did int64
		var prov, cprov []byte
		var childText string
		if err := rows.Scan(&cid, &did, &h.Kind, &h.Rig, &h.ID, &h.Title, &h.Body, &prov, &cprov, &childText); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(prov, &h.Provenance); err != nil {
			return nil, fmt.Errorf("document %d provenance: %w", did, err)
		}
		if err := json.Unmarshal(cprov, &h.ChildProvenance); err != nil {
			return nil, fmt.Errorf("chunk %d provenance: %w", cid, err)
		}
		h.SetIDs(did, cid, childText)
		out[cid] = h
	}
	return out, rows.Err()
}
