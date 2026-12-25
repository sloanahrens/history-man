package beads

import (
	"sync"
	"time"
)

// Row is one bead from bd list, notes included.
type Row struct {
	ID        string    `json:"id"`
	UpdatedAt time.Time `json:"updated_at"`
	Notes     string    `json:"notes"`
}

// Listings holds the last parsed listing per root's bead work directory; safe
// for concurrent use, zero value ready.
type Listings struct{ rows sync.Map }

// Store replaces dir's rows with a copy of rows.
func (l *Listings) Store(dir string, rows []Row) {
	l.rows.Store(dir, append([]Row{}, rows...))
}

// Rows reports dir's rows and whether dir was listed.
func (l *Listings) Rows(dir string) ([]Row, bool) {
	v, ok := l.rows.Load(dir)
	if !ok {
		return nil, false
	}
	return append([]Row{}, v.([]Row)...), true
}

// Take returns dir's rows and forgets them, so only one reader gets the
// listing.
func (l *Listings) Take(dir string) ([]Row, bool) {
	v, ok := l.rows.LoadAndDelete(dir)
	if !ok {
		return nil, false
	}
	return append([]Row{}, v.([]Row)...), true
}
