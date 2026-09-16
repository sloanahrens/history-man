// Package beads ingests work beads through the bd CLI only — never Dolt —
// so it survives schema migrations.
package beads

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/source"
)

type Beads struct{ BD string }

func (b Beads) Name() string { return "beads" }

func (b Beads) bin() string {
	if b.BD == "" {
		return "bd"
	}
	return b.BD
}

func (b Beads) run(ctx context.Context, root config.Root, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, b.bin(), append([]string{"-C", root.Path}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("bd %v in %s: %w: %s", args, root.Path, err, errb.String())
	}
	return out.Bytes(), nil
}

func (b Beads) List(ctx context.Context, root config.Root) ([]source.Listing, error) {
	raw, err := b.run(ctx, root, "list", "--json", "--limit", "0", "--status", "open,in_progress,blocked,deferred,closed")
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID        string    `json:"id"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("bd list json: %w", err)
	}
	out := make([]source.Listing, len(rows))
	for i, r := range rows {
		out[i] = source.Listing{ID: r.ID, UpdatedAt: r.UpdatedAt}
	}
	return out, nil
}

func (b Beads) Fetch(ctx context.Context, root config.Root, id string) (model.Document, error) {
	raw, err := b.run(ctx, root, "show", id, "--json", "--include-comments")
	if err != nil {
		return model.Document{}, err
	}
	var arr []Issue
	if err := json.Unmarshal(raw, &arr); err != nil || len(arr) == 0 {
		return model.Document{}, fmt.Errorf("bd show %s: bad json (%v)", id, err)
	}
	d := Render(arr[0])
	d.Rig = root.Name
	d.Provenance.Rig = root.Name
	return d, nil
}
