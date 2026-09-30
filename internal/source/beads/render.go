package beads

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/model"
)

type Comment struct {
	Author    string `json:"author"`
	CreatedAt string `json:"created_at"`
	Text      string `json:"text"`
}

type Dep struct {
	IssueID     string `json:"issue_id"`
	DependsOnID string `json:"depends_on_id"`
	Type        string `json:"type"`
}

type Issue struct {
	ID                 string    `json:"id"`
	Title              string    `json:"title"`
	Status             string    `json:"status"`
	IssueType          string    `json:"issue_type"`
	Priority           int       `json:"priority"`
	Labels             []string  `json:"labels"`
	Description        string    `json:"description"`
	AcceptanceCriteria string    `json:"acceptance_criteria"`
	Notes              string    `json:"notes"`
	CreatedAt          string    `json:"created_at"`
	UpdatedAt          string    `json:"updated_at"`
	Comments           []Comment `json:"comments"`
	Dependencies       []Dep     `json:"dependencies"`
}

// Render produces the parent body and the units the chunker splits. Body
// order: header, description, acceptance, notes, comments, deps.
func Render(iss Issue) model.Document {
	var b strings.Builder
	var units []model.Unit
	fmt.Fprintf(&b, "# %s (%s) [%s %s P%d]", iss.Title, iss.ID, iss.Status, iss.IssueType, iss.Priority)
	if len(iss.Labels) > 0 {
		fmt.Fprintf(&b, " labels: %s", strings.Join(iss.Labels, ", "))
	}
	// The header line is a unit of its own: without it a bead with only a
	// title has no chunk and can never be returned, and title words reach
	// neither full-text search nor the embedding.
	units = append(units, model.Unit{Text: b.String(), Provenance: model.Provenance{Field: "title"}})
	b.WriteString("\n\n")
	add := func(field, heading, text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", heading, text)
		// Text stays a byte-for-byte slice of the body. chunk.Window locates a
		// child by exact, then whitespace-collapsed, substring match, so a unit
		// carrying anything the body does not contain — a title prefix, say —
		// sends locate to (0, false) and windows the head of the body instead of
		// the matched section, defeating the truncation behaviour the design
		// specifies. Context for embedding belongs at embed time, where the
		// document title is already at hand.
		units = append(units, model.Unit{Text: text, Provenance: model.Provenance{Field: field}})
	}
	// Bookkeeping is written into the description only; a comment quoting
	// such a line is discussion and keeps it.
	add("description", "Description", dropBookkeeping(iss.Description))
	add("acceptance", "Acceptance", iss.AcceptanceCriteria)
	for _, sec := range noteSections(iss.Notes) {
		field, heading := "notes:"+sec.name, "Notes: "+sec.name
		if sec.name == "" { // text before the first "## " heading, or notes with no headings
			field, heading = "notes", "Notes"
		}
		add(field, heading, sec.text)
	}
	for i, c := range iss.Comments {
		add(fmt.Sprintf("comment:%d", i+1), fmt.Sprintf("Comment %d (%s, %s)", i+1, c.Author, c.CreatedAt), c.Text)
	}
	var deps []string
	for _, d := range iss.Dependencies {
		if d.IssueID == iss.ID {
			deps = append(deps, d.DependsOnID)
		}
	}
	if len(deps) > 0 {
		fmt.Fprintf(&b, "depends on: %s\n", strings.Join(deps, ", "))
	}
	body := b.String()
	sum := sha256.Sum256([]byte(body))
	var upd *time.Time
	// bd emits Dolt timestamps, which carry fractional seconds. Go's parser
	// accepts an optional fraction regardless of the layout, so RFC3339 would
	// work too, but naming RFC3339Nano says so out loud and keeps Render visibly
	// in step with List, which decodes the same field into a time.Time through
	// encoding/json. A value that parses to nothing leaves upd nil; Fetch is
	// what turns that into an error, since it is the one that can.
	if t, err := time.Parse(time.RFC3339Nano, iss.UpdatedAt); err == nil {
		upd = &t
	}
	// bd always emits an integer priority (checked against `bd show --json` and
	// `bd list --json`), and 0 is a real P0, not "unset" — so there is no value
	// to distinguish from absent and Priority is always set. The pointer exists
	// for the kinds that carry no priority at all.
	p := iss.Priority
	return model.Document{
		Kind: model.KindBead, SourceID: iss.ID, Title: iss.Title, Body: body,
		Metadata:        model.Metadata{Status: iss.Status, Type: iss.IssueType, Priority: &p, Labels: iss.Labels, Deps: deps, UpdatedAt: iss.UpdatedAt},
		Provenance:      model.Provenance{ID: iss.ID, UpdatedAt: iss.UpdatedAt},
		ContentHash:     hex.EncodeToString(sum[:]),
		SourceUpdatedAt: upd,
		Units:           units,
	}
}

type section struct{ name, text string }

// noteSections splits notes on "## " headings; text before the first
// heading (or all of it, when there are none) is the unnamed section.
func noteSections(notes string) []section {
	if strings.TrimSpace(notes) == "" {
		return nil
	}
	var out []section
	cur := section{name: ""}
	for _, line := range strings.Split(notes, "\n") {
		if strings.HasPrefix(line, "## ") {
			if strings.TrimSpace(cur.text) != "" {
				out = append(out, cur)
			}
			cur = section{name: strings.TrimSpace(line[3:])}
			continue
		}
		cur.text += line + "\n"
	}
	if strings.TrimSpace(cur.text) != "" {
		out = append(out, cur)
	}
	return out
}

// bookkeeping are the key: value lines gastown writes into beads for its own
// dispatch and agent state. They are not history (attached_vars repeats the
// title twice), and in half the town's beads they would outweigh the words
// that are. A landing record's fields and "commit:" links are history and
// are not listed.
var bookkeeping = map[string]bool{
	"attached_molecule": true, "attached_formula": true, "attached_at": true,
	"attached_vars": true, "attached_args": true, "formula_vars": true,
	"dispatched_by": true, "convoy_id": true,
	"role_type": true, "agent_state": true, "hook_bead": true, "active_mr": true,
	"cleanup_status": true, "notification_level": true,
}

// dropBookkeeping removes bookkeeping lines from text.
func dropBookkeeping(text string) string {
	if !strings.Contains(text, ": ") {
		return text
	}
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for _, l := range lines {
		if key, _, ok := strings.Cut(l, ": "); ok && bookkeeping[key] {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
