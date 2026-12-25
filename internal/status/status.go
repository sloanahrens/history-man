// Package status answers "can I trust hm's answers right now": database and
// schema, sync staleness per (source, rig), embeddings missing for the
// current model, the vector index, and the model runtimes.
package status

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/health"
	"github.com/sloanahrens/history-man/internal/store"
)

type SourceRow struct {
	Source      string     `json:"source"`
	Rig         string     `json:"rig"`
	Configured  bool       `json:"configured"` // false: data from a rig no longer in config; never judged
	Documents   int        `json:"documents"`
	Tombstones  int        `json:"tombstones"`
	FetchFailed int        `json:"fetch_failed"`
	LastSync    *time.Time `json:"last_sync"` // null: no sync of this (source, rig) has succeeded
	Age         string     `json:"age,omitempty"`
	Stale       bool       `json:"stale"`        // last success older than 2x the sync interval
	LastAttempt *time.Time `json:"last_attempt"` // null: never tried
	LastError   string     `json:"last_error,omitempty"`
	Failing     bool       `json:"failing"` // the latest attempt failed
}

// DB states. Stable values for machines; the text is in DBError.
const (
	DBOK          = "ok"
	DBUnreachable = "unreachable"
	DBUnmigrated  = "unmigrated"
)

type Report struct {
	DB               string         `json:"db"`
	DBError          string         `json:"db_error,omitempty"`
	SchemaVersion    int            `json:"schema_version"`
	SchemaLatest     int            `json:"schema_latest"`
	Sources          []SourceRow    `json:"sources"`
	Chunks           int            `json:"chunks"`
	Embedded         map[string]int `json:"embedded_by_model"`
	CurrentModel     string         `json:"current_model"`
	StaleModelChunks int            `json:"stale_model_chunks"`
	// OldestUnembeddedAge is how long the oldest chunk without a vector for
	// the current model has waited; empty when nothing is pending.
	OldestUnembeddedAge string            `json:"oldest_unembedded_age,omitempty"`
	IndexPresent        bool              `json:"index_present"`
	Queries             *store.QueryStats `json:"queries,omitempty"` // interactive calls in the last hour; nil when the store could not be read
	Embed               health.Runtime    `json:"embed"`
	Rerank              health.Runtime    `json:"rerank"` // the primary reranker
	// RerankFallback is the reranker behind a composite provider
	// (jev+llamacpp); nil when the config names a single one.
	RerankFallback *health.Runtime `json:"rerank_fallback,omitempty"`
	Healthy        bool            `json:"healthy"`
	Problems       []string        `json:"problems,omitempty"` // why not healthy
	Warnings       []string        `json:"warnings,omitempty"` // worth knowing; not unhealthy

	// oldestPending is the age it took OldestUnembeddedAge from; judge turns
	// it into a problem past pendingMaxAge.
	oldestPending time.Duration
	// pendingMaxAge is the limit oldestPending is judged against: see
	// pendingLimit. Collect sets it from the configured sync interval.
	pendingMaxAge time.Duration
}

// PendingMaxAge is the floor on how long a chunk may wait for its vector
// before status calls it a problem: the embedder is down, or sync is starved
// by queries. The limit is the larger of this and twice sync_interval, since
// a run embeds what it can within its budget and the next run finishes the
// rest; see pendingLimit.
const PendingMaxAge = 30 * time.Minute

// pendingLimit is the age past which pending chunks are a problem: the
// larger of PendingMaxAge and twice the sync interval, the same multiple a
// source uses to read stale.
func pendingLimit(syncInterval time.Duration) time.Duration {
	return max(PendingMaxAge, 2*syncInterval)
}

// Input is what Collect reads. Store is nil when the database could not be
// opened; DBErr then says why. Model is the current embedder's own name
// (provider.Embedder.Model()), which is what vectors are stored under.
type Input struct {
	Store   *store.Store
	DBErr   error
	Config  config.Config
	Roots   []config.Root
	Sources []string
	// GitSources names the sources that read git: a NoGit root has no git dir.
	GitSources []string
	Model      string
	Client     *http.Client
}

// Collect builds the report. It never fails for an unhealthy system — that
// is the report's job — only for a database that answers and then errors
// mid-report, which the CLI treats as an execution error (exit 2).
func Collect(ctx context.Context, in Input, now time.Time) (Report, error) {
	r := Report{CurrentModel: in.Model, Embedded: map[string]int{},
		pendingMaxAge: pendingLimit(in.Config.SyncInterval.Duration)}
	r.Embed = health.Check(ctx, in.Client, in.Config.Embed)
	r.Rerank, r.RerankFallback = health.CheckRerank(ctx, in.Client, in.Config.Rerank)
	var err error
	if r.SchemaLatest, err = store.LatestSchemaVersion(); err != nil {
		return r, err
	}
	if in.Store == nil {
		r.DB, r.DBError = DBUnreachable, fmt.Sprint(in.DBErr)
		r.Sources = rows(in, nil, now)
		return r.judge().withFetch(in, now).withNoGit(in), nil
	}
	r.DB = DBOK
	if r.SchemaVersion, err = in.Store.SchemaVersion(ctx); err != nil {
		return r, err
	}
	if r.SchemaVersion < r.SchemaLatest {
		// Reachable but not (fully) migrated: the tables status reads may
		// not exist yet.
		r.DB = DBUnmigrated
		r.Sources = rows(in, nil, now)
		return r.judge().withFetch(in, now).withNoGit(in), nil
	}
	stats, err := in.Store.SourceStats(ctx)
	if err != nil {
		return r, err
	}
	r.Sources = rows(in, stats, now)
	if r.Chunks, err = in.Store.ChunkCount(ctx); err != nil {
		return r, err
	}
	if r.Embedded, err = in.Store.EmbeddingCounts(ctx); err != nil {
		return r, err
	}
	if r.StaleModelChunks, err = in.Store.StaleChunks(ctx, in.Model); err != nil {
		return r, err
	}
	if r.StaleModelChunks > 0 {
		// Best-effort age: reporting only, and a store too old to have
		// chunks.created_at is already flagged (schema behind the binary).
		if oldest, ok, err := in.Store.OldestUnembedded(ctx, in.Model); err == nil && ok {
			r.oldestPending = now.Sub(oldest)
			r.OldestUnembeddedAge = r.oldestPending.Round(time.Minute).String()
		}
	}
	if r.IndexPresent, err = in.Store.HasIndex(ctx, in.Model); err != nil {
		return r, err
	}
	// Best-effort: the queries line is reporting, not health. A store too
	// old to have query_log (schema behind the binary) is already flagged.
	if st, err := in.Store.QueryStats(ctx, now.Add(-time.Hour)); err == nil {
		r.Queries = &st
	}
	return r.judge().withFetch(in, now).withNoGit(in), nil
}

// FetchMaxAge is how long a rig clone may go unfetched before status warns.
const FetchMaxAge = 24 * time.Hour

// withFetch adds fetchWarnings when the commits source is configured.
func (r Report) withFetch(in Input, now time.Time) Report {
	for _, s := range in.Sources {
		if s == "commits" {
			r.Warnings = append(r.Warnings, fetchWarnings(in.Roots, now)...)
		}
	}
	return r
}

// withNoGit adds one warning per git-reading source on each tracker-only root.
func (r Report) withNoGit(in Input) Report {
	for _, src := range in.Sources {
		if !slices.Contains(in.GitSources, src) {
			continue
		}
		for _, root := range in.Roots {
			if root.NoGit {
				r.Warnings = append(r.Warnings, fmt.Sprintf("%s/%s: not read: no git directory", src, root.Name))
			}
		}
	}
	return r
}

// fetchWarnings names each repository the commits source reads that was
// last fetched more than FetchMaxAge ago. hm reads commits from origin's
// refs and never fetches, so such a repository's history lags origin. The
// freshness is measured where the commits source reads — the root's GitDir,
// the rig's bare .repo.git when there is one, else the clone's own .git —
// because whoever fetches one does not fetch the other. A repository never
// fetched, or one with no FETCH_HEAD file, is not judged.
func fetchWarnings(roots []config.Root, now time.Time) []string {
	var w []string
	for _, root := range roots {
		if !root.IsRig {
			continue
		}
		gitDir := root.GitDir
		if gitDir == "" {
			gitDir = filepath.Join(root.Path, ".git")
		}
		repo := filepath.Base(gitDir)
		fi, err := os.Stat(filepath.Join(gitDir, "FETCH_HEAD"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			w = append(w, fmt.Sprintf("commits/%s: cannot tell when %s was last fetched: %v", root.Name, repo, err))
			continue
		}
		if age := now.Sub(fi.ModTime()); age > FetchMaxAge {
			w = append(w, fmt.Sprintf("commits/%s: %s last fetched %s ago; hm never fetches, so its commit history lags origin",
				root.Name, repo, age.Round(time.Hour)))
		}
	}
	return w
}

// rows lists every configured (source, rig) — so one never synced is
// visible, not absent — except a git-reading source on a tracker-only root,
// which is not read there; then any the store still holds data for that is no
// longer configured, which is shown but never judged.
func rows(in Input, stats map[string]*store.SourceStat, now time.Time) []SourceRow {
	seen := map[string]bool{}
	var out []SourceRow
	add := func(src, rig string, configured bool) {
		k := src + "/" + rig
		if seen[k] {
			return
		}
		seen[k] = true
		row := SourceRow{Source: src, Rig: rig, Configured: configured}
		if st := stats[k]; st != nil {
			row.Documents, row.Tombstones, row.FetchFailed, row.LastSync = st.Documents, st.Tombstones, st.FetchFailed, st.RanAt
			row.LastAttempt, row.LastError = st.AttemptedAt, st.AttemptError
		}
		if configured {
			row.Failing = row.LastError != ""
			if row.LastSync != nil {
				age := now.Sub(*row.LastSync)
				row.Age = age.Round(time.Second).String()
				row.Stale = age > 2*in.Config.SyncInterval.Duration
			}
		}
		out = append(out, row)
	}
	for _, src := range in.Sources {
		for _, root := range in.Roots {
			// A tracker-only root has no git directory: not read (withNoGit says why).
			if root.NoGit && slices.Contains(in.GitSources, src) {
				continue
			}
			add(src, root.Name, true)
		}
	}
	keys := make([]string, 0, len(stats))
	for k := range stats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		add(stats[k].Source, stats[k].Rig, false)
	}
	return out
}

// Behind returns the configured (source, rig) rows that are stale or failing.
func Behind(in Input, stats map[string]*store.SourceStat, now time.Time) []SourceRow {
	var out []SourceRow
	for _, r := range rows(in, stats, now) {
		if r.Configured && (r.Stale || r.Failing) {
			out = append(out, r)
		}
	}
	return out
}

// judge sets Healthy and says why not. A (source, rig) never attempted is
// not a problem — a fresh install before its first sync is healthy. One
// whose latest attempt failed, or whose last success is stale, is.
func (r Report) judge() Report {
	var p, w []string
	switch r.DB {
	case DBUnreachable:
		p = append(p, "database unreachable: "+r.DBError)
	case DBUnmigrated:
		p = append(p, fmt.Sprintf("database schema %d behind binary %d: run hm up", r.SchemaVersion, r.SchemaLatest))
	}
	if r.Embed.Status == health.Unreachable {
		p = append(p, fmt.Sprintf("embed %s unreachable at %s", r.Embed.Provider, r.Embed.URL))
	}
	if r.Rerank.Status == health.Unreachable {
		p = append(p, fmt.Sprintf("rerank %s unreachable at %s", r.Rerank.Provider, r.Rerank.URL))
	}
	// Behind a fallback a primary with no key is a warning: queries are still
	// scored. A fallback that is down is a problem only while the primary
	// cannot answer either; otherwise it is lost redundancy.
	if fb := r.RerankFallback; fb != nil {
		primaryUp := r.Rerank.Status == health.OK
		if r.Rerank.Status == health.KeyMissing {
			w = append(w, fmt.Sprintf("rerank %s has no usable key, so %s scores queries: %s",
				r.Rerank.Provider, fb.Provider, r.Rerank.Error))
		}
		if fb.Status == health.Unreachable {
			msg := fmt.Sprintf("rerank fallback %s unreachable at %s", fb.Provider, fb.URL)
			if primaryUp {
				w = append(w, msg)
			} else {
				p = append(p, msg)
			}
		}
	}
	for _, s := range r.Sources {
		if s.Failing {
			p = append(p, fmt.Sprintf("%s/%s latest sync failed: %s", s.Source, s.Rig, s.LastError))
		}
		if s.Stale {
			p = append(p, fmt.Sprintf("%s/%s last synced %s ago", s.Source, s.Rig, s.Age))
		}
		if s.FetchFailed > 0 {
			w = append(w, fmt.Sprintf("%s/%s: %d ids failed to fetch last run (retried next run)", s.Source, s.Rig, s.FetchFailed))
		}
	}
	// A rig no longer configured is never judged, but live documents it still
	// holds get a warning so a retired root does not sit frozen unnoticed.
	unconfigured := map[string]int{}
	for _, s := range r.Sources {
		if !s.Configured && s.Documents > 0 {
			unconfigured[s.Rig] += s.Documents
		}
	}
	for _, rig := range slices.Sorted(maps.Keys(unconfigured)) {
		w = append(w, fmt.Sprintf("%s: unconfigured rig still holds %d documents", rig, unconfigured[rig]))
	}
	if r.StaleModelChunks > 0 {
		if r.oldestPending > r.pendingMaxAge {
			p = append(p, fmt.Sprintf("%d chunks unembedded for %s (embedder down, or sync starved by queries)", r.StaleModelChunks, r.OldestUnembeddedAge))
		} else {
			w = append(w, fmt.Sprintf("%d chunks lack a %s vector (embedded by the next sync)", r.StaleModelChunks, r.CurrentModel))
		}
	}
	if r.DB == DBOK && !r.IndexPresent && r.Embedded[r.CurrentModel] > 0 {
		w = append(w, "no vector index for "+r.CurrentModel+": run hm reindex")
	}
	r.Problems, r.Warnings, r.Healthy = p, w, len(p) == 0
	return r
}
