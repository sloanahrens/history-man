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
	b.WriteString("\n\n")
	add := func(field, heading, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", heading, strings.TrimSpace(text))
		units = append(units, model.Unit{Text: iss.Title + "\n" + text, Provenance: model.Provenance{Field: field}})
	}
	add("description", "Description", iss.Description)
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
	if t, err := time.Parse(time.RFC3339, iss.UpdatedAt); err == nil {
		upd = &t
	}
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
