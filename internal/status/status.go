// Package status answers "can I trust hm's answers right now": database and
// schema, sync staleness per (source, rig), embeddings missing for the
// current model, the vector index, and the model runtimes.
package status

import (
	"context"
	"fmt"
	"net/http"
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
	IndexPresent     bool           `json:"index_present"`
	Embed            health.Runtime `json:"embed"`
	Rerank           health.Runtime `json:"rerank"`
	Healthy          bool           `json:"healthy"`
	Problems         []string       `json:"problems,omitempty"` // why not healthy
	Warnings         []string       `json:"warnings,omitempty"` // worth knowing; not unhealthy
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
	Model   string
	Client  *http.Client
}

// Collect builds the report. It never fails for an unhealthy system — that
// is the report's job — only for a database that answers and then errors
// mid-report, which the CLI treats as an execution error (exit 2).
func Collect(ctx context.Context, in Input, now time.Time) (Report, error) {
	r := Report{CurrentModel: in.Model, Embedded: map[string]int{}}
	r.Embed = health.Check(ctx, in.Client, in.Config.Embed)
	r.Rerank = health.Check(ctx, in.Client, in.Config.Rerank)
	var err error
	if r.SchemaLatest, err = store.LatestSchemaVersion(); err != nil {
		return r, err
	}
	if in.Store == nil {
		r.DB, r.DBError = DBUnreachable, fmt.Sprint(in.DBErr)
		r.Sources = rows(in, nil, now)
		return r.judge(), nil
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
		return r.judge(), nil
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
	if r.IndexPresent, err = in.Store.HasIndex(ctx, in.Model); err != nil {
		return r, err
	}
	return r.judge(), nil
}

// rows lists every configured (source, rig) — so one never synced is
// visible, not absent — then any the store still holds data for that is no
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
	for _, rt := range []struct {
		name string
		h    health.Runtime
	}{{"embed", r.Embed}, {"rerank", r.Rerank}} {
		if rt.h.Status == health.Unreachable {
			p = append(p, fmt.Sprintf("%s %s unreachable at %s", rt.name, rt.h.Provider, rt.h.URL))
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
	if r.StaleModelChunks > 0 {
		w = append(w, fmt.Sprintf("%d chunks lack a %s vector (embedded by the next sync)", r.StaleModelChunks, r.CurrentModel))
	}
	if r.DB == DBOK && !r.IndexPresent && r.Embedded[r.CurrentModel] > 0 {
		w = append(w, "no vector index for "+r.CurrentModel+": run hm reindex")
	}
	r.Problems, r.Warnings, r.Healthy = p, w, len(p) == 0
	return r
}
