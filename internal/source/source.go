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

type Source interface {
	Name() string
	List(ctx context.Context, root config.Root) ([]Listing, error)
	Fetch(ctx context.Context, root config.Root, id string) (model.Document, error)
}
