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
	Documents   int        `json:"documents"`
	Tombstones  int        `json:"tombstones"`
	FetchFailed int        `json:"fetch_failed"`
	LastSync    *time.Time `json:"last_sync"` // null: no sync of this (source, rig) has succeeded
	Age         string     `json:"age,omitempty"`
	Stale       bool       `json:"stale"`
}

type Report struct {
	DB               string         `json:"db"` // "ok" or the error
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
	Problems         []string       `json:"problems,omitempty"`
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
// is the report's job — only for a database that answers and then errors.
func Collect(ctx context.Context, in Input, now time.Time) (Report, error) {
	r := Report{CurrentModel: in.Model, Embedded: map[string]int{}}
	r.Embed = health.Check(ctx, in.Client, in.Config.Embed)
	r.Rerank = health.Check(ctx, in.Client, in.Config.Rerank)
	var err error
	if r.SchemaLatest, err = store.LatestSchemaVersion(); err != nil {
		return r, err
	}
	if in.Store == nil {
		r.DB = fmt.Sprint(in.DBErr)
		r.Sources = rows(in, nil, now)
		return r.judge(), nil
	}
	r.DB = "ok"
	if r.SchemaVersion, err = in.Store.SchemaVersion(ctx); err != nil {
		return r, err
	}
	if r.SchemaVersion == 0 {
		// Reachable but never migrated: nothing else can be read yet.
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

// rows lists every configured (source, rig) — so one that has never
// synced is visible, not absent — plus any the store still holds data for
// (a rig since removed from config).
func rows(in Input, stats map[string]*store.SourceStat, now time.Time) []SourceRow {
	seen := map[string]bool{}
	var out []SourceRow
	add := func(src, rig string) {
		k := src + "/" + rig
		if seen[k] {
			return
		}
		seen[k] = true
		row := SourceRow{Source: src, Rig: rig}
		if st := stats[k]; st != nil {
			row.Documents, row.Tombstones, row.FetchFailed, row.LastSync = st.Documents, st.Tombstones, st.FetchFailed, st.RanAt
		}
		out = append(out, row)
	}
	for _, src := range in.Sources {
		for _, root := range in.Roots {
			add(src, root.Name)
		}
	}
	keys := make([]string, 0, len(stats))
	for k := range stats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		add(stats[k].Source, stats[k].Rig)
	}
	anySynced := false
	for _, row := range out {
		anySynced = anySynced || row.LastSync != nil
	}
	limit := 2 * in.Config.SyncInterval.Duration
	for i := range out {
		row := &out[i]
		if row.LastSync == nil {
			// Before the first sync anywhere, nothing is stale. After it, a
			// (source, rig) that has never succeeded is failing every run —
			// the rig bd cannot list, the root that is gone.
			row.Stale = anySynced
			continue
		}
		age := now.Sub(*row.LastSync)
		row.Age = age.Round(time.Second).String()
		row.Stale = age > limit
	}
	return out
}

// judge sets Healthy and says why not. Stale-model chunks and a missing
// index are reported but do not make hm unhealthy: the next sync embeds the
// former, and search works (slower) without the latter.
func (r Report) judge() Report {
	var p []string
	if r.DB != "ok" {
		p = append(p, "database: "+r.DB)
	} else if r.SchemaVersion < r.SchemaLatest {
		p = append(p, fmt.Sprintf("schema %d behind binary %d: run hm up", r.SchemaVersion, r.SchemaLatest))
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
		switch {
		case s.Stale && s.LastSync == nil:
			p = append(p, fmt.Sprintf("%s/%s has never synced", s.Source, s.Rig))
		case s.Stale:
			p = append(p, fmt.Sprintf("%s/%s last synced %s ago", s.Source, s.Rig, s.Age))
		}
	}
	r.Problems, r.Healthy = p, len(p) == 0
	return r
}
