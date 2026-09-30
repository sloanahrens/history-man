package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sloanahrens/history-man/internal/model"
)

// ErrNotFound is returned when a document id does not exist.
var ErrNotFound = errors.New("not found")

// UpsertDocument stores d and replaces its chunks. When the content hash is
// unchanged and the document is live it keeps the chunks (and so their
// embeddings) and only refreshes metadata, provenance and timestamps, which
// can move without the body moving; changed is then false.
func (s *Store) UpsertDocument(ctx context.Context, d model.Document, chunks []model.Chunk) (id int64, changed bool, err error) {
	meta, err := json.Marshal(d.Metadata)
	if err != nil {
		return 0, false, err
	}
	prov, err := json.Marshal(d.Provenance)
	if err != nil {
		return 0, false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	var oldHash string
	var deleted bool
	err = tx.QueryRow(ctx, `select id, content_hash, deleted_at is not null from documents where kind=$1 and rig=$2 and source_id=$3 for update`,
		d.Kind, d.Rig, d.SourceID).Scan(&id, &oldHash, &deleted)
	switch {
	case err == nil && oldHash == d.ContentHash && !deleted:
		if _, err := tx.Exec(ctx, `update documents set title=$2, metadata=$3, provenance=$4, source_updated_at=$5, synced_at=now() where id=$1`,
			id, d.Title, meta, prov, d.SourceUpdatedAt); err != nil {
			return 0, false, err
		}
		return id, false, tx.Commit(ctx)
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return 0, false, err
	}
	err = tx.QueryRow(ctx, `
		insert into documents (kind, rig, source_id, title, body, metadata, provenance, content_hash, source_updated_at, synced_at, deleted_at)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,now(),null)
		on conflict (kind, rig, source_id) do update set
		  title=excluded.title, body=excluded.body, metadata=excluded.metadata, provenance=excluded.provenance,
		  content_hash=excluded.content_hash, source_updated_at=excluded.source_updated_at, synced_at=now(), deleted_at=null
		returning id`, d.Kind, d.Rig, d.SourceID, d.Title, d.Body, meta, prov, d.ContentHash, d.SourceUpdatedAt).Scan(&id)
	if err != nil {
		return 0, false, err
	}
	if _, err := tx.Exec(ctx, `delete from chunks where document_id=$1`, id); err != nil {
		return 0, false, err
	}
	for _, c := range chunks {
		cp, err := json.Marshal(c.Provenance)
		if err != nil {
			return 0, false, err
		}
		if _, err := tx.Exec(ctx, `insert into chunks (document_id, ordinal, text, provenance) values ($1,$2,$3,$4)`, id, c.Ordinal, c.Text, cp); err != nil {
			return 0, false, fmt.Errorf("chunk %d: %w", c.Ordinal, err)
		}
	}
	return id, true, tx.Commit(ctx)
}

// Tombstone marks a live document deleted. Its chunks and embeddings stay,
// so tombstones remain queryable with IncludeDeleted.
func (s *Store) Tombstone(ctx context.Context, kind model.Kind, rig, sourceID string) error {
	_, err := s.pool.Exec(ctx, `update documents set deleted_at=now() where kind=$1 and rig=$2 and source_id=$3 and deleted_at is null`, kind, rig, sourceID)
	return err
}

// SourceIDs maps each live document's source id to its content hash.
func (s *Store) SourceIDs(ctx context.Context, kind model.Kind, rig string) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `select source_id, content_hash from documents where kind=$1 and rig=$2 and deleted_at is null`, kind, rig)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, h string
		if err := rows.Scan(&id, &h); err != nil {
			return nil, err
		}
		out[id] = h
	}
	return out, rows.Err()
}

// GetDocument loads one document by row id, tombstoned or not; Units are
// not stored and come back empty.
func (s *Store) GetDocument(ctx context.Context, id int64) (model.Document, error) {
	d, err := scanDocument(s.pool.QueryRow(ctx, `select `+documentCols+` from documents where id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, fmt.Errorf("document %d: %w", id, ErrNotFound)
	}
	return d, err
}

const documentCols = `id, kind, rig, source_id, title, body, metadata, provenance, content_hash, source_updated_at`

// scanDocument reads one row of documentCols.
func scanDocument(row pgx.Row) (model.Document, error) {
	var d model.Document
	var id int64
	var meta, prov []byte
	if err := row.Scan(&id, &d.Kind, &d.Rig, &d.SourceID, &d.Title, &d.Body, &meta, &prov, &d.ContentHash, &d.SourceUpdatedAt); err != nil {
		return d, err
	}
	if err := json.Unmarshal(meta, &d.Metadata); err != nil {
		return d, fmt.Errorf("document %d metadata: %w", id, err)
	}
	if err := json.Unmarshal(prov, &d.Provenance); err != nil {
		return d, fmt.Errorf("document %d provenance: %w", id, err)
	}
	return d, nil
}

// DocumentBySource loads one document by its source identity, tombstoned or
// not; deleted reports which. ErrNotFound when the store has never held it.
func (s *Store) DocumentBySource(ctx context.Context, kind model.Kind, rig, sourceID string) (d model.Document, deleted bool, err error) {
	var id int64
	err = s.pool.QueryRow(ctx, `select id, deleted_at is not null from documents where kind=$1 and rig=$2 and source_id=$3`,
		kind, rig, sourceID).Scan(&id, &deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, false, fmt.Errorf("%s %s/%s: %w", kind, rig, sourceID, ErrNotFound)
	}
	if err != nil {
		return d, false, err
	}
	d, err = s.GetDocument(ctx, id)
	return d, deleted, err
}

// DocumentsByBead loads the live bead documents with this id, in any rig,
// ordered by rig. An id no rig holds is an empty result.
func (s *Store) DocumentsByBead(ctx context.Context, id string) ([]model.Document, error) {
	rows, err := s.pool.Query(ctx, `select `+documentCols+` from documents
		where kind='bead' and source_id=$1 and deleted_at is null order by rig`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Document{}
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// VerdictsByMR loads an MR's live verdicts, newest review first. An MR id
// no verdict carries is an empty result.
func (s *Store) VerdictsByMR(ctx context.Context, mr string) ([]model.Document, error) {
	rows, err := s.pool.Query(ctx, `select `+documentCols+` from documents
		where kind='verdict' and provenance->>'mr' = $1 and deleted_at is null
		order by metadata->>'updated_at' desc nulls last, source_id`, mr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Document{}
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RigsOfBead lists the rigs holding a bead with this id, live ones first,
// then by name. Bead ids carry a rig prefix, so more than one is rare.
func (s *Store) RigsOfBead(ctx context.Context, id string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `select rig from documents where kind='bead' and source_id=$1
		order by deleted_at is not null, rig`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// NeighborIDs is a bead's 1-hop dependency neighbourhood within its rig:
// every id it depends on (as recorded, synced or not, live or not — the
// caller resolves them) plus the live beads that depend on it.
func (s *Store) NeighborIDs(ctx context.Context, rig, beadID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		select jsonb_array_elements_text(metadata->'deps') from documents where kind='bead' and rig=$1 and source_id=$2
		union
		select source_id from documents where kind='bead' and rig=$1 and deleted_at is null and metadata->'deps' ? $2
		order by 1`, rig, beadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != beadID {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}
