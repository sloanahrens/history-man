// Package beads ingests work beads through the bd CLI only — never Dolt —
// so it survives schema migrations.
package beads

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/source"
)

type Beads struct {
	BD       string
	Listings *Listings
}

func (b Beads) Name() string   { return "beads" }
func (Beads) Kind() model.Kind { return model.KindBead }

// Version is the bead renderer's version (see source.Versioned).
// 2: dispatch and agent-state bookkeeping lines dropped.
func (Beads) Version() string { return "2" }

func (b Beads) bin() string {
	if b.BD == "" {
		return "bd"
	}
	return b.BD
}

func (b Beads) run(ctx context.Context, root config.Root, args ...string) ([]byte, error) {
	dir := root.BeadsWorkDir()
	cmd := exec.CommandContext(ctx, b.bin(), append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("bd %v in %s: %w: %s", args, dir, err, errb.String())
	}
	return out.Bytes(), nil
}

// List asks bd for every bead with --all, not a status list. Sync tombstones
// every stored id a listing omits, so a list that leaves a status out deletes
// that status's beads: a work bead is hooked for the whole life of a polecat
// session and a pinned bead indefinitely, and bd lets a town configure more
// statuses (status.custom), so a hardcoded list is a snapshot that goes stale.
// --all overrides bd's default filter and returns every status (checked against
// the explicit nine-status list on a rig with hooked and deferred beads: the
// same 5282 beads).
func (b Beads) List(ctx context.Context, root config.Root) ([]source.Listing, error) {
	raw, err := b.run(ctx, root, "list", "--json", "--limit", "0", "--all")
	if err != nil {
		return nil, err
	}
	var rows []Row
	if err := json.Unmarshal(UnwrapEnvelope(raw), &rows); err != nil {
		return nil, fmt.Errorf("bd list json: %w", err)
	}
	out := make([]source.Listing, len(rows))
	for i, r := range rows {
		out[i] = source.Listing{ID: r.ID, UpdatedAt: r.UpdatedAt}
	}
	if b.Listings != nil {
		b.Listings.Store(root.BeadsWorkDir(), rows)
	}
	return out, nil
}

func (b Beads) Fetch(ctx context.Context, root config.Root, id string) (model.Document, error) {
	raw, err := b.run(ctx, root, "show", id, "--json", "--include-comments")
	if err != nil {
		return model.Document{}, err
	}
	var arr []Issue
	if err := json.Unmarshal(UnwrapEnvelope(raw), &arr); err != nil {
		return model.Document{}, fmt.Errorf("bd show %s: bad json: %w", id, err)
	}
	if len(arr) == 0 {
		// A well-formed but empty array — or a null, which unmarshals to the
		// same nil slice without error — names no bead. Report that, rather
		// than a decode failure that never happened.
		return model.Document{}, fmt.Errorf("bd show %s: no bead in response", id)
	}
	d := Render(arr[0])
	if d.SourceUpdatedAt == nil {
		// Every bead bd returns carries updated_at, and a document stored
		// without it has no cursor position for sync to order by. Failing here
		// keeps the loss visible instead of writing a nil the next reader has
		// to interpret.
		return model.Document{}, fmt.Errorf("bd show %s: updated_at %q is not RFC3339", id, arr[0].UpdatedAt)
	}
	d.Rig = root.Name
	d.Provenance.Rig = root.Name
	return d, nil
}
