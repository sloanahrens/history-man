package query

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sloanahrens/history-man/internal/chunk"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
)

// Via values on related hits.
const (
	ViaSemantic    = "semantic"
	ViaDepSemantic = "dep+semantic"
	ViaDep         = "dep"
)

// ErrAmbiguous is returned when a bead id is held by more than one rig and
// no rig was named.
var ErrAmbiguous = errors.New("bead id held by more than one rig")

// Related returns work near a bead: a query on its title and description,
// the bead itself excluded, each hit tagged dep+semantic when it is also a
// 1-hop dependency neighbour and semantic otherwise; neighbours that did
// not score are appended after, tagged dep. rig may be empty unless the id
// is held by more than one rig.
//
// Dep hits carry Score 0 and no ChildProvenance: nothing matched, the
// dependency graph put them there. Neighbours are looked up within the
// bead's rig; a dependency on a bead in another rig is not followed.
func Related(ctx context.Context, d Deps, beadID, rig string, limit int) ([]model.Hit, error) {
	if rig == "" {
		rigs, err := d.Store.RigsOfBead(ctx, beadID)
		if err != nil {
			return nil, err
		}
		switch len(rigs) {
		case 0:
			return nil, fmt.Errorf("bead %s: %w (not synced?)", beadID, store.ErrNotFound)
		case 1:
			rig = rigs[0]
		default:
			return nil, fmt.Errorf("bead %s is in rigs %s: %w; name one with --rig", beadID, strings.Join(rigs, ", "), ErrAmbiguous)
		}
	}
	doc, _, err := d.Store.DocumentBySource(ctx, model.KindBead, rig, beadID)
	if err != nil {
		return nil, err
	}
	hits, err := Query(ctx, d, strings.TrimSpace(doc.Title+"\n"+descriptionOf(doc.Body)), model.Filter{}, limit+1)
	if err != nil {
		return nil, err
	}
	neighbors, err := d.Store.NeighborIDs(ctx, rig, beadID)
	if err != nil {
		return nil, err
	}
	isDep := map[string]bool{}
	for _, n := range neighbors {
		isDep[n] = true
	}
	var out []model.Hit
	seen := map[string]bool{}
	for _, h := range hits {
		dep := h.Kind == model.KindBead && h.Rig == rig
		if dep && h.ID == beadID {
			continue
		}
		h.Via = ViaSemantic
		if dep && isDep[h.ID] {
			h.Via = ViaDepSemantic
		}
		out = append(out, h)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	// Seen only after the cut: a neighbour the limit dropped comes back
	// below as dep rather than vanishing.
	for _, h := range out {
		if h.Via == ViaDepSemantic {
			seen[h.ID] = true
		}
	}
	for _, n := range neighbors {
		if seen[n] {
			continue
		}
		nd, deleted, err := d.Store.DocumentBySource(ctx, model.KindBead, rig, n)
		if errors.Is(err, store.ErrNotFound) || deleted {
			continue // not synced yet, or gone
		}
		if err != nil {
			return nil, err
		}
		body, truncated := chunk.Window(nd.Body, "")
		out = append(out, model.Hit{Kind: model.KindBead, Rig: rig, ID: n, Title: nd.Title, Body: body, Truncated: truncated,
			Provenance: nd.Provenance, Via: ViaDep, Synthetic: true})
	}
	for i := range out {
		out[i].Rank = i + 1
	}
	if out == nil {
		out = []model.Hit{}
	}
	return out, nil
}

// descriptionOf returns the Description section of a rendered bead body
// (see beads.Render): from its heading to the next section heading or the
// closing "depends on:" line.
func descriptionOf(body string) string {
	const h = "## Description\n"
	i := strings.Index(body, h)
	if i < 0 {
		return ""
	}
	rest := body[i+len(h):]
	for _, end := range []string{"\n## ", "\ndepends on: "} {
		if j := strings.Index(rest, end); j >= 0 {
			rest = rest[:j]
		}
	}
	return strings.TrimSpace(rest)
}
