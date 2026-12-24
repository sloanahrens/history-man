// Package source defines what every ingestion source provides: a cheap
// listing for cursor diffs and a fetch for changed items.
package source

import (
	"context"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
)

type Listing struct {
	ID        string
	UpdatedAt time.Time
}

// Versioned is a Source whose rendering has its own version. Sync folds it
// into that source's content hashes and cursor, so bumping it re-renders
// that source's documents and no others'.
type Versioned interface {
	Version() string
}

type Source interface {
	Name() string
	// Kind is the kind of every document the source produces. Sync diffs the
	// listing against, and tombstones under, this kind.
	Kind() model.Kind
	List(ctx context.Context, root config.Root) ([]Listing, error)
	Fetch(ctx context.Context, root config.Root, id string) (model.Document, error)
}

// Explainer is a Source that says what its last List read as one line of counts.
type Explainer interface {
	Explain(root config.Root) string
}

// GitReader is a Source that reads git; config.Root.NoGit marks a root with none.
type GitReader interface {
	Source
	ReadsGit() bool
}
