// Package sync runs incremental ingestion: list → diff against cursor →
// fetch changed → chunk → upsert → tombstone what the listing no longer
// holds → embed pending chunks.
package sync

import (
	"context"
	"fmt"
	"io"
	"maps"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/chunk"
	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/gate"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/store"
)

type Deps struct {
	Store    *store.Store
	Embedder provider.Embedder
	Sources  []source.Source
	Roots    []config.Root
	Log      io.Writer
	// Deadline, when set, is when the run stops taking on work: no more
	// fetches or embed batches, the cursor left so the next run continues.
	// The plugin sets it inside the daemon's timeout, so a run finishes
	// rather than being killed mid-write.
	Deadline time.Time
	// Now is the clock the deadline is read against; nil means time.Now.
	Now func() time.Time
	// Gate bounds GPU work; embed batches ask as gate.Batch, so queries go
	// first. nil embeds without waiting.
	Gate gate.Gate
}

// Options narrows a run; empty fields mean all.
type Options struct{ Rig, Source string }

type RigReport struct {
	Rig         string `json:"rig"`
	Source      string `json:"source"`
	Listed      int    `json:"listed"`
	Fetched     int    `json:"fetched"`
	Changed     int    `json:"changed"`
	Tombstoned  int    `json:"tombstoned"`
	FetchFailed int    `json:"fetch_failed"`
	Err         string `json:"error,omitempty"`
	// Skipped is why this (source, rig) was not run: neither run nor failed.
	Skipped string `json:"skipped,omitempty"`
	// storeErr marks Err as a database failure rather than a source one. A
	// source may fail for one rig and the run carries on; the database is
	// shared, so its failure fails the run.
	storeErr                bool
	budget                  bool // stopped fetching at the deadline
	chunksOld, chunksReused int  // the rewritten documents' chunk counts
}

type Report struct {
	Rigs              []RigReport `json:"rigs"`
	Embedded          int         `json:"embedded"`
	EmbedFailed       int         `json:"embed_failed"`
	RetiredTombstoned int         `json:"retired_tombstoned"`
	// BudgetReached says the run stopped at its Deadline with work left;
	// the next run continues from the cursor. Not an error.
	BudgetReached bool `json:"budget_reached,omitempty"`
	// Skipped says why the run did nothing (another sync held the lock).
	Skipped string `json:"skipped,omitempty"`
	// Changed sums the rigs; ChunksOld and ChunksReused count rewritten chunks.
	Changed      int `json:"changed"`
	ChunksOld    int `json:"chunks_old"`
	ChunksReused int `json:"chunks_reused"`
}

// past reports whether the run's deadline has passed.
func (d Deps) past() bool {
	if d.Deadline.IsZero() {
		return false
	}
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	return now().After(d.Deadline)
}

// embedBatch is small, so batch work holds the GPU in short stretches and an
// interactive caller waits no longer than one batch's embed.
const embedBatch = 16

// PipelineVersion is folded into every stored content hash and recorded in
// each cursor. A document is re-chunked only when its hash changes, and a
// source's hash covers only what it rendered — so a change to rendering,
// unit splitting or the chunker would never reach documents whose source
// did not change. Bump this with any such change: a cursor written by
// another version is ignored, so the next sync fetches and re-processes
// everything once. A var, not a const, so tests can bump it.
var PipelineVersion = "1"

// Run syncs every selected (source, rig) and then embeds pending chunks. A
// failure in one rig is reported in its RigReport and the run continues.
// Run returns an error — exit 2 at the CLI — when the options name no known
// rig or source, when a source failed on every rig it ran against, on any
// database error, or when the embedder rejected every chunk it was given.
// The Report is filled in either way.
func Run(ctx context.Context, d Deps, o Options) (Report, error) {
	var rep Report
	if err := validate(d, o); err != nil {
		return rep, err
	}
	var whole, storeErrs []string
sources:
	for _, src := range d.Sources {
		if o.Source != "" && src.Name() != o.Source {
			continue
		}
		ran, failed := 0, 0
		var first string
		for _, root := range d.Roots {
			if o.Rig != "" && root.Name != o.Rig {
				continue
			}
			if d.past() {
				rep.BudgetReached = true
				break sources
			}
			// A source that reads git has nothing to read on a tracker-only
			// root: not run, so neither run nor failed; other roots decide.
			if gr, ok := src.(source.GitReader); root.NoGit && ok && gr.ReadsGit() {
				rep.Rigs = append(rep.Rigs, RigReport{Rig: root.Name, Source: src.Name(), Skipped: "no git directory"})
				continue
			}
			rr := syncOne(ctx, d, src, root)
			rep.BudgetReached = rep.BudgetReached || rr.budget
			// Status judges on the latest attempt, failed ones included.
			// Recording can only fail with the database, which the run
			// already reports.
			if err := d.Store.RecordAttempt(ctx, src.Name(), root.Name, time.Now().UTC(), rr.Err); err != nil && rr.Err == "" {
				rr = rr.failStore("record attempt", err)
			}
			ran++
			if rr.Err != "" {
				failed++
				if first == "" {
					first = root.Name + ": " + rr.Err
				}
				fmt.Fprintf(d.Log, "sync %s/%s: %s\n", src.Name(), root.Name, rr.Err)
			}
			if rr.storeErr {
				storeErrs = append(storeErrs, fmt.Sprintf("%s/%s: %s", src.Name(), root.Name, rr.Err))
			}
			rep.Rigs = append(rep.Rigs, rr)
		}
		if ran > 0 && failed == ran {
			whole = append(whole, fmt.Sprintf("%s failed on every rig (%d); first: %s", src.Name(), ran, first))
		}
	}
	for _, rr := range rep.Rigs {
		rep.Changed += rr.Changed
		rep.ChunksOld += rr.chunksOld
		rep.ChunksReused += rr.chunksReused
	}
	// A full run retires the beads of rigs that left the config; narrowed runs don't.
	if o.Rig == "" && o.Source == "" {
		var err error
		if rep.RetiredTombstoned, err = retireBeads(ctx, d); err != nil {
			storeErrs = append(storeErrs, err.Error())
		}
	}
	// Embed before judging the run: documents stored by the rigs that got
	// through should not wait a whole interval for their vectors.
	emb, failed, err := EmbedPending(ctx, d)
	rep.Embedded, rep.EmbedFailed = emb, failed
	rep.BudgetReached = rep.BudgetReached || d.past()
	if len(storeErrs) > 0 {
		return rep, fmt.Errorf("database: %s", storeErrs[0])
	}
	if err != nil {
		return rep, err
	}
	if len(whole) > 0 {
		return rep, fmt.Errorf("%s", whole[0])
	}
	return rep, nil
}

func validate(d Deps, o Options) error {
	if o.Source != "" {
		ok := false
		names := make([]string, 0, len(d.Sources))
		for _, s := range d.Sources {
			ok = ok || s.Name() == o.Source
			names = append(names, s.Name())
		}
		if !ok {
			return fmt.Errorf("unknown source %q (sources: %s)", o.Source, strings.Join(names, ", "))
		}
	}
	if o.Rig != "" {
		ok := false
		for _, r := range d.Roots {
			ok = ok || r.Name == o.Rig
		}
		if !ok {
			return fmt.Errorf("unknown rig %q", o.Rig)
		}
	}
	return nil
}

func syncOne(ctx context.Context, d Deps, src source.Source, root config.Root) RigReport {
	rr := RigReport{Rig: root.Name, Source: src.Name()}
	kind := src.Kind()
	listing, err := src.List(ctx, root)
	if err != nil {
		rr.Err = err.Error()
		return rr
	}
	rr.Listed = len(listing)
	cur, err := d.Store.GetCursor(ctx, src.Name(), root.Name)
	if err != nil {
		return rr.failStore("read cursor", err)
	}
	live, err := d.Store.SourceIDs(ctx, kind, root.Name)
	if err != nil {
		return rr.failStore("list stored ids", err)
	}
	// An empty listing over live documents is far likelier to be a broken
	// source (a moved root, a bd that answers []) than a rig whose every
	// document was deleted; refuse rather than tombstone the rig.
	if len(listing) == 0 && len(live) > 0 {
		rr.Err = fmt.Sprintf("empty listing but %d live documents; refusing to tombstone them all", len(live))
		if ex, ok := src.(source.Explainer); ok {
			if why := ex.Explain(root); why != "" {
				rr.Err += ": " + why
			}
		}
		return rr
	}

	pipeline := PipelineVersion
	if v, ok := src.(source.Versioned); ok {
		pipeline += "." + v.Version()
	}
	if cur.Pipeline != pipeline {
		cur.IDs = map[string]time.Time{} // written by another pipeline: fetch everything
	}
	listed := make(map[string]bool, len(listing))
	next := store.Cursor{IDs: map[string]time.Time{}, Pipeline: pipeline}
	for _, l := range listing {
		listed[l.ID] = true
		if prev, ok := cur.IDs[l.ID]; ok && !l.UpdatedAt.After(prev) {
			next.IDs[l.ID] = prev
			continue
		}
		if d.past() {
			// Out of time: keep the previous position so the next run
			// fetches it; like a failed fetch, the stored document stays.
			rr.budget = true
			if prev, ok := cur.IDs[l.ID]; ok {
				next.IDs[l.ID] = prev
			}
			continue
		}
		doc, err := src.Fetch(ctx, root, l.ID)
		if err != nil {
			// Keep the previous position (or none), so the id is fetched again
			// next run; the stored document, if any, stays live.
			fmt.Fprintf(d.Log, "fetch %s/%s/%s: %v\n", src.Name(), root.Name, l.ID, err)
			rr.FetchFailed++
			next.Failed = append(next.Failed, l.ID)
			if prev, ok := cur.IDs[l.ID]; ok {
				next.IDs[l.ID] = prev
			}
			continue
		}
		rr.Fetched++
		doc, cleaned := cleanDocument(doc)
		if cleaned {
			fmt.Fprintf(d.Log, "clean %s/%s/%s: removed NUL or invalid UTF-8\n", src.Name(), root.Name, l.ID)
		}
		// The hash carries the global pipeline version only: a source's own
		// version forces the re-fetch (the cursor above), and only documents
		// whose render actually changed get new chunks and new vectors.
		doc.ContentHash = "p" + PipelineVersion + ":" + doc.ContentHash
		_, changed, old, reused, err := d.Store.UpsertDocumentStats(ctx, doc, chunk.Split(doc.Units))
		if err != nil {
			// The cursor is not written, so this run's stored ids are fetched
			// again next run; the upserts are idempotent by hash.
			return rr.failStore("store "+l.ID, err)
		}
		if changed {
			rr.Changed++
		}
		rr.chunksOld, rr.chunksReused = rr.chunksOld+old, rr.chunksReused+reused
		next.IDs[l.ID] = l.UpdatedAt
	}
	for id := range live {
		if listed[id] {
			continue
		}
		if err := d.Store.Tombstone(ctx, kind, root.Name, id); err != nil {
			return rr.failStore("tombstone "+id, err)
		}
		rr.Tombstoned++
	}
	next.RanAt = time.Now().UTC()
	if rr.budget {
		// Not a completed sync: last-synced stays where it was, so a source
		// that never finishes inside its budget shows as stale.
		next.RanAt = cur.RanAt
	}
	if err := d.Store.PutCursor(ctx, src.Name(), root.Name, next); err != nil {
		return rr.failStore("write cursor", err)
	}
	return rr
}

func (rr RigReport) failStore(what string, err error) RigReport {
	rr.Err, rr.storeErr = what+": "+err.Error(), true
	return rr
}

// retireBeads tombstones a retired rig's bead when a configured rig holds the
// same id live, the configured copy being the current one. It returns the count.
func retireBeads(ctx context.Context, d Deps) (int, error) {
	rigs, err := d.Store.BeadRigs(ctx)
	if err != nil {
		return 0, fmt.Errorf("list bead rigs: %w", err)
	}
	held, configured := map[string]string{}, map[string]bool{}
	for _, root := range d.Roots {
		configured[root.Name] = true
		ids, err := d.Store.SourceIDs(ctx, model.KindBead, root.Name)
		if err != nil {
			return 0, fmt.Errorf("list bead ids of %s: %w", root.Name, err)
		}
		maps.Copy(held, ids)
	}
	n := 0
	for _, rig := range rigs {
		if configured[rig] {
			continue
		}
		ids, err := d.Store.SourceIDs(ctx, model.KindBead, rig)
		if err != nil {
			return n, fmt.Errorf("list retired rig %s: %w", rig, err)
		}
		for id := range ids {
			if _, ok := held[id]; !ok {
				continue
			}
			if err := d.Store.Tombstone(ctx, model.KindBead, rig, id); err != nil {
				return n, fmt.Errorf("tombstone %s under retired rig %s: %w", id, rig, err)
			}
			n++
		}
	}
	return n, nil
}

// EmbedPending embeds every live chunk that lacks a vector for the current
// model, with its document title as context, one gated batch of embedBatch at
// a time so interactive callers go first. A failed batch is retried one
// chunk at a time, so one chunk the provider rejects costs only itself: it
// stays pending (stale in status) and no error is returned. An error means
// a database failure, or an embedder that rejected every chunk it was
// given (more than one) — a provider that is down, not a stale count.
func EmbedPending(ctx context.Context, d Deps) (done, failed int, err error) {
	done, failed, err = embedPending(ctx, d)
	if err != nil {
		return done, failed, fmt.Errorf("embed pending: %w", err)
	}
	if failed > 1 && done == 0 {
		return done, failed, fmt.Errorf("embedder %s failed all %d pending chunks", d.Embedder.Model(), failed)
	}
	return done, failed, nil
}

func embedPending(ctx context.Context, d Deps) (done, failed int, err error) {
	model := d.Embedder.Model()
	var after int64
	for {
		if d.past() {
			return done, failed, nil // the next run embeds the rest
		}
		rows, err := d.Store.ChunksMissingEmbedding(ctx, model, after, embedBatch)
		if err != nil {
			return done, failed, err
		}
		if len(rows) == 0 {
			return done, failed, nil
		}
		after = rows[len(rows)-1].ID
		release, ok, err := d.acquire(ctx)
		if err != nil {
			return done, failed, err
		}
		if !ok {
			// Out of budget waiting for the GPU: the next run embeds the rest.
			return done, failed, nil
		}
		bd, bf, berr := d.embedBatchRows(ctx, rows)
		release()
		done, failed = done+bd, failed+bf
		if berr != nil {
			return done, failed, berr
		}
	}
}

// acquire takes one GPU slot for a batch. ok false means the budget ran out
// (or ctx ended) before a slot came free: the rows stay pending.
func (d Deps) acquire(ctx context.Context) (release func(), ok bool, err error) {
	if d.Gate == nil {
		return func() {}, true, nil
	}
	by := d.Deadline
	if by.IsZero() {
		by = time.Now().Add(24 * time.Hour)
	}
	return d.Gate.Acquire(ctx, gate.Batch, by)
}

// embedBatchRows embeds one batch, retrying one chunk at a time when the
// batch fails, so one chunk the provider rejects costs only itself: it stays
// pending (stale in status) and no error is returned. An error is a database
// failure, or a context that ended.
func (d Deps) embedBatchRows(ctx context.Context, rows []store.ChunkRow) (done, failed int, err error) {
	embedErr, dbErr := embedRows(ctx, d, rows)
	if dbErr != nil {
		return done, failed, dbErr
	}
	if embedErr == nil {
		return len(rows), 0, nil
	}
	fmt.Fprintf(d.Log, "embed batch of %d: %v; retrying one at a time\n", len(rows), embedErr)
	for _, r := range rows {
		embedErr, dbErr := embedRows(ctx, d, []store.ChunkRow{r})
		switch {
		case dbErr != nil:
			return done, failed, dbErr
		case ctx.Err() != nil:
			return done, failed, ctx.Err()
		case embedErr != nil:
			fmt.Fprintf(d.Log, "embed chunk %d: %v\n", r.ID, embedErr)
			failed++
		default:
			done++
		}
	}
	return done, failed, nil
}

// embedRows embeds and stores rows. It separates the provider's failure,
// which leaves the rows pending, from the database's, which ends the run.
func embedRows(ctx context.Context, d Deps, rows []store.ChunkRow) (embedErr, dbErr error) {
	texts := make([]string, len(rows))
	ids := make([]int64, len(rows))
	for i, r := range rows {
		texts[i], ids[i] = EmbedText(r.Title, r.Text), r.ID
	}
	vecs, err := d.Embedder.Embed(ctx, texts)
	if err != nil {
		return err, nil
	}
	if len(vecs) != len(rows) {
		return fmt.Errorf("embedder returned %d vectors for %d texts", len(vecs), len(rows)), nil
	}
	return nil, d.Store.PutEmbeddings(ctx, d.Embedder.Model(), d.Embedder.Dim(), ids, vecs)
}

// EmbedText is what gets embedded for a child: the document title gives a
// section or comment the context its own text lacks. Query embeds the
// query text alone.
func EmbedText(title, text string) string {
	if title == "" {
		return text
	}
	return title + "\n\n" + text
}
