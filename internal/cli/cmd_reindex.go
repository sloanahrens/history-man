package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/sloanahrens/history-man/internal/gate"
	"github.com/sloanahrens/history-man/internal/store"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

func init() { Register("reindex", cmdReindex) }

type reindexReport struct {
	Model        string `json:"model"`
	Dim          int    `json:"dim"`
	Embedded     int    `json:"embedded"`
	EmbedFailed  int    `json:"embed_failed"`
	IndexCreated bool   `json:"index_created"`
	IndexPresent bool   `json:"index_present"`
	// StaleChunks are live chunks still without a vector for Model after
	// this run: the signal that reindex got through only part of the set.
	StaleChunks int `json:"stale_chunks"`
}

// cmdReindex embeds every chunk the current model lacks, then builds that
// model's vector index. Embedding comes first so the index dimension is the
// one the model's stored vectors actually have, not a config fallback.
func cmdReindex(ctx context.Context, args []string, out *Output) error {
	if len(args) > 0 {
		return ExitError{2, fmt.Errorf("unexpected arguments %q", args)}
	}
	d, err := loadDeps(ctx)
	if err != nil {
		return err
	}
	defer d.store.Close()
	release, held, err := d.store.TryLock(ctx, store.SyncLock)
	if err != nil {
		return ExitError{2, fmt.Errorf("sync lock: %w", err)}
	}
	if !held {
		// Run by hand: doing nothing at exit 0 would read as done.
		return ExitError{2, fmt.Errorf("another hm sync or reindex is running; retry when it finishes")}
	}
	defer release()
	rep := reindexReport{Model: d.embedder.Model()}
	rep.Embedded, rep.EmbedFailed, err = hmsync.EmbedPending(ctx, hmsync.Deps{Store: d.store, Embedder: d.embedder, Log: os.Stderr,
		Gate: gate.NewPG(d.store.Pool(), d.cfg.Gate.Slots)})
	if err != nil {
		return ExitError{2, err}
	}
	if rep.Dim, err = d.store.StoredDim(ctx, rep.Model); err != nil {
		return ExitError{2, err}
	}
	if rep.Dim > 0 {
		if rep.IndexCreated, err = d.store.EnsureIndex(ctx, rep.Model, rep.Dim); err != nil {
			return ExitError{2, err}
		}
	}
	if rep.IndexPresent, err = d.store.HasIndex(ctx, rep.Model); err != nil {
		return ExitError{2, err}
	}
	if rep.StaleChunks, err = d.store.StaleChunks(ctx, rep.Model); err != nil {
		return ExitError{2, err}
	}
	if out.JSON {
		return out.Print(rep)
	}
	return printReindex(out.W, rep)
}

func printReindex(w io.Writer, r reindexReport) error {
	index := "none (no vectors yet)"
	switch {
	case r.IndexCreated:
		index = "created"
	case r.IndexPresent:
		index = "present"
	}
	_, err := fmt.Fprintf(w, "model %s dim %d   embedded=%d embed_failed=%d stale=%d   index %s\n",
		r.Model, r.Dim, r.Embedded, r.EmbedFailed, r.StaleChunks, index)
	return err
}
