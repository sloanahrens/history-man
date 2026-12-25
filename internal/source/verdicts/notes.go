package verdicts

// Bead notes are the second half of the verdict source. gastown 4d764adc
// (gt-v4ssj.6) deleted the refinery and its editorial package, so nothing
// writes refs/notes/om any more; the daemon landing worker (gastown
// internal/land) records each review's outcome on the WORK BEAD instead — a
// "MERGE REJECTION (attempt N): <class> - <reason>" block with
// Branch/Target/MR, one "- id:<id> sev:<sev> <path>:<line> — <title>" line per
// finding, Score/Unresolved/Head, and a "LANDING RECORD" block on success
// (gastown internal/land/note.go, FormatRejectionNote and
// LandingRecord.NoteBlock). This file reads those blocks the way verdicts.go
// reads the notes ref: one document per review, the same kind and metadata,
// so hm context's verdict search, MR pins and same-patch exclusion cover new
// reviews too. The 583 historical git-note verdicts stay where they are.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/source/beads"
)

// Block markers. land's defuseMarkers rewrites any of these that turn up
// inside quoted gate output ("MERGE-REJECTION", "LANDING-RECORD"), so a
// quoted line can never open a block.
const (
	rejectionOpen = "MERGE REJECTION (attempt "
	landingOpen   = "LANDING RECORD"
)

// rejectionHeader splits "MERGE REJECTION (attempt 3): <class> - <reason>".
// land omits the class when it classified nothing; every class it does write
// (review, gate, tests, policy, om-editorial) is a single token, so the
// separator is only taken when exactly that leads the line.
var rejectionHeader = regexp.MustCompile(`^MERGE REJECTION \(attempt ([0-9]+)\): (?:(\S+) - )?(.*)$`)

// beadRow is the part of a `bd list --json` row this reader uses.
// bd list carries the notes unless asked for --brief.
type beadRow struct {
	ID        string `json:"id"`
	UpdatedAt string `json:"updated_at"`
	Notes     string `json:"notes"`
}

// noteVerdict is one parsed block: the review, the work bead whose notes it
// sits in, and when that bead last changed (the listing's cursor position).
type noteVerdict struct {
	block   noteBlock
	bead    string
	updated time.Time
}

// noteBlock is one MERGE REJECTION or LANDING RECORD block. The fields are
// what land writes, nothing more: everything falsy is a field the block did
// not carry.
type noteBlock struct {
	landing  bool
	attempt  int
	class    string // failure class; empty when land classified nothing
	reason   string
	branch   string
	target   string
	mr       string
	head     string
	findings []finding
	score    float64
	hasScore bool
	// unresolved are the om finding ids still open at the rejection;
	// conflicting the files that conflicted; gateTail the last lines of the
	// output of the step that failed, as land indents them under "Gate tail:".
	unresolved  string
	conflicting string
	gateTail    []string

	// LANDING RECORD only.
	landedCommit string
	patchID      string
	base         string
	gateResult   string
	omVerdict    string
	route        string
	landedAt     string
}

// id is the document id: the identity CONTEXT.md gives a verdict,
// <mr|landed>:<head_sha>, whenever the block names both the head and what
// reviewed it, so a review the refinery also wrote as a git note remains one
// document rather than two. An older block names no head, and one rejection
// names no MR: those fall back to the work bead plus the attempt, which are
// stable because land only appends blocks — it never rewrites one.
func (b noteBlock) id(bead string) string {
	switch {
	case b.landing && b.head != "":
		return "landed:" + b.head
	case !b.landing && b.mr != "" && b.head != "":
		return b.mr + ":" + b.head
	case b.landing:
		return bead + ":landed"
	default:
		return bead + ":reject" + strconv.Itoa(b.attempt)
	}
}

// status is the review outcome. A landing record names it outright; a
// rejection names it in prose, and there the om verdict is what the reader
// wants to know — land rejects on tests or the gate as readily as on om, and
// says so when om approved the head anyway.
func (b noteBlock) status() string {
	if b.landing {
		if b.omVerdict != "" {
			return verdictToken(b.omVerdict)
		}
		return "landed"
	}
	return rejectionStatus(b.reason)
}

// verdictToken is the status an om_verdict makes. The field usually holds the
// verdict alone ("approve", "skipped"), but land writes a message in its place
// when om did not run ("error:attempt 1: om review did not run: context
// deadline exceeded") and one manual landing wrote a score beside it
// ("approve/0.60"). Status is filtered on and sorted, so it is one token; the
// message itself stays in the document's body.
func verdictToken(s string) string {
	if i := strings.IndexAny(s, " \t:/"); i > 0 {
		return s[:i]
	}
	return s
}

// rejectionStatus reads the om verdict the reason names, in the two wordings
// the refinery and land use ("om requested changes (score 0.50, 5
// finding(s))", "om-editorial APPROVED this head (0.72)"). A reason that
// names neither is still a rejection, so request_changes is the default.
func rejectionStatus(reason string) string {
	l := strings.ToLower(reason)
	switch {
	case strings.Contains(l, "requested changes"), strings.Contains(l, "request_changes"), strings.Contains(l, "request changes"):
		return "request_changes"
	case strings.Contains(l, "approved"), strings.Contains(l, "approve"):
		return "approve"
	}
	return "request_changes"
}

// loadNotes reads every work bead's notes through bd and replaces the cached
// bead-note verdicts. It takes the rows the beads source already read when a
// shared Listings holds them; run alone, or after a failed beads listing, it
// reads the whole listing itself with the beads source's call, --all not a
// status list. bd list carries each bead's notes already.
//
// A bd that fails fails the rig. Sync tombstones the ids a listing omits, so
// a run that answered with the git notes alone while bd was down would delete
// every review it could not read.
func (v *Verdicts) loadNotes(ctx context.Context, root config.Root) (map[string]*noteVerdict, error) {
	byID := map[string]*noteVerdict{}
	listed, withNotes, withReview := 0, 0, 0
	if v.BD != "" {
		dir := root.BeadsWorkDir()
		var rows []beadRow
		shared := false
		if v.Listings != nil {
			if taken, ok := v.Listings.Take(dir); ok {
				shared = true
				for _, r := range taken {
					rows = append(rows, beadRow{ID: r.ID, UpdatedAt: r.UpdatedAt.Format(time.RFC3339Nano), Notes: r.Notes})
				}
			}
		}
		if !shared {
			// Every status: a work bead is hooked while a polecat respins it,
			// and a review that a listing missed is a review sync tombstones.
			raw, err := v.bd(ctx, dir, "list", "--json", "--limit", "0", "--all")
			if err != nil {
				return nil, err
			}
			// The installed bd may print the payload bare or wrap it in a
			// schema_version envelope; the beads source reads both through the
			// same unwrap, and so must this reader (hm-y0u). A page is refused
			// there, so a truncated listing never reads as the whole.
			if err := json.Unmarshal(beads.UnwrapEnvelope(raw), &rows); err != nil {
				return nil, fmt.Errorf("bd list json in %s: %w", dir, err)
			}
		}
		for _, r := range rows {
			listed++
			if strings.TrimSpace(r.Notes) != "" {
				withNotes++
			}
			blocks := parseNotes(r.Notes)
			if len(blocks) == 0 {
				continue
			}
			withReview++
			updated, _ := time.Parse(time.RFC3339Nano, r.UpdatedAt)
			for _, b := range blocks {
				id := b.id(r.ID)
				if prev, dup := byID[id]; dup {
					// land never rewrites a block, so two blocks claiming one id
					// is a note a human edited; the first is the one that was
					// written, and the loss is reported rather than silent.
					v.logf("verdicts %s: %s: skipping %s block: %s already holds that id\n", root.Name, r.ID, blockName(b), prev.bead)
					continue
				}
				byID[id] = &noteVerdict{block: b, bead: r.ID, updated: updated.UTC()}
			}
		}
	}
	v.mu.Lock()
	if v.notes == nil {
		v.notes = map[string]map[string]*noteVerdict{}
	}
	v.notes[root.GitDir] = byID
	if v.counts == nil {
		v.counts = map[string]listCounts{}
	}
	v.counts[root.GitDir] = listCounts{beadsListed: listed, beadsWithNotes: withNotes, beadsWithReview: withReview}
	v.mu.Unlock()
	return byID, nil
}

func blockName(b noteBlock) string {
	if b.landing {
		return "LANDING RECORD"
	}
	return "MERGE REJECTION"
}

// bd runs bd in dir, the root's BeadsWorkDir, the same way the beads source
// does and with the same error shape: a bd that cannot answer is the rig's,
// not this call's.
func (v *Verdicts) bd(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, v.BD, append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("bd %v in %s: %w: %s", args, dir, err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// parseNotes returns the verdict blocks of one bead's notes, in the order
// land appended them.
func parseNotes(notes string) []noteBlock {
	if !strings.Contains(notes, rejectionOpen) && !strings.Contains(notes, landingOpen) {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(notes, "\r\n", "\n"), "\n")
	var out []noteBlock
	for i := 0; i < len(lines); {
		switch {
		case strings.HasPrefix(lines[i], rejectionOpen):
			b, next, ok := parseRejection(lines, i)
			if ok {
				out = append(out, b)
			}
			i = next
		case lines[i] == landingOpen:
			b, next := parseLanding(lines, i)
			out = append(out, b)
			i = next
		default:
			i++
		}
	}
	return out
}

// parseRejection reads the block opening at lines[start]. Every field land
// writes is a single line (NoteField collapses an agent-supplied value onto
// one), and the block holds nothing else: the first line that is not one of
// them ends it. That is what keeps the free text an agent appends afterwards —
// and the READY TO LAND block land writes next — out of the block.
//
// A marker whose header does not parse is not a block this reader can serve:
// it reports false so the caller drops it rather than render a review with
// nothing in it.
func parseRejection(lines []string, start int) (noteBlock, int, bool) {
	m := rejectionHeader.FindStringSubmatch(lines[start])
	if m == nil {
		return noteBlock{}, start + 1, false
	}
	attempt, _ := strconv.Atoi(m[1])
	b := noteBlock{attempt: attempt, class: m[2], reason: strings.TrimSpace(m[3])}
	for i := start + 1; i < len(lines); i++ {
		line := lines[i]
		switch {
		case strings.HasPrefix(line, "- id:"):
			if f, ok := parseFinding(line); ok {
				b.findings = append(b.findings, f)
			}
		case strings.HasPrefix(line, "Gate tail:"):
			for i++; i < len(lines) && strings.HasPrefix(lines[i], "  | "); i++ {
				b.gateTail = append(b.gateTail, strings.TrimPrefix(lines[i], "  | "))
			}
			return b, i, true
		default:
			v, ok := rejectionField(line)
			if !ok {
				return b, i, true
			}
			switch {
			case strings.HasPrefix(line, "Branch:"):
				b.branch = v
			case strings.HasPrefix(line, "Target:"):
				b.target = v
			case strings.HasPrefix(line, "MR:"):
				b.mr = beadRef(v)
			case strings.HasPrefix(line, "Head:"):
				b.head = v
			case strings.HasPrefix(line, "Unresolved:"):
				b.unresolved = v
			case strings.HasPrefix(line, "Conflicting:"):
				b.conflicting = v
			case strings.HasPrefix(line, "Score:"):
				if s, err := strconv.ParseFloat(v, 64); err == nil {
					b.score, b.hasScore = s, true
				}
			}
		}
	}
	return b, len(lines), true
}

// rejectionField reports whether a line is one of the rejection's own
// "Name: value" fields, and returns the value. Anything else ends the block.
func rejectionField(line string) (string, bool) {
	for _, name := range []string{"Branch", "Target", "MR", "Head", "Unresolved", "Conflicting", "Score"} {
		if v, ok := fieldValue(line, name); ok {
			return v, true
		}
	}
	return "", false
}

// parseLanding reads the LANDING RECORD opening at lines[start]. The fields
// are read by name rather than in order because two writers exist: land writes
// landed_commit first, while the overseer's manual landings (before the
// landing worker was built) opened with bead and rig and carried short shas.
// bead and rig are recognised to keep the block open; the row's id, which the
// note is attached to, and the root name are what the document is built from.
func parseLanding(lines []string, start int) (noteBlock, int) {
	b := noteBlock{landing: true}
	for i := start + 1; i < len(lines); i++ {
		line := lines[i]
		var name, value string
		for _, n := range []string{"landed_commit", "patch_id", "target", "base", "branch", "head", "gate_result", "om_verdict", "om_score", "route", "landed_at", "bead", "rig"} {
			if v, ok := fieldValue(line, n); ok {
				name, value = n, v
				break
			}
		}
		if name == "" {
			return b, i
		}
		switch name {
		case "bead", "rig":
			// Redundant with the row and the root; nothing to record.
		case "landed_commit":
			b.landedCommit = value
		case "patch_id":
			b.patchID = value
		case "target":
			b.target = value
		case "base":
			b.base = value
		case "branch":
			b.branch = value
		case "head":
			b.head = value
		case "gate_result":
			b.gateResult = value
		case "om_verdict":
			b.omVerdict = value
		case "om_score":
			// The record's om_score is a float64 whose zero value is what an
			// unset one writes, so a zero is "om recorded no score", not a
			// review that scored nothing.
			if s, err := strconv.ParseFloat(value, 64); err == nil && s != 0 {
				b.score, b.hasScore = s, true
			}
		case "route":
			b.route = value
		case "landed_at":
			b.landedAt = value
		}
	}
	return b, len(lines)
}

// fieldValue returns the value of a "Name: value" line.
func fieldValue(line, name string) (string, bool) {
	v, ok := strings.CutPrefix(line, name+":")
	if !ok {
		return "", false
	}
	return strings.TrimSpace(v), true
}

// parseFinding reads one "- id:<id> sev:<sev> <path>:<line> — <title>" line,
// the shape land.FormatRejectionNote writes for each finding.
func parseFinding(line string) (finding, bool) {
	rest, ok := strings.CutPrefix(line, "- id:")
	if !ok {
		return finding{}, false
	}
	var f finding
	id, rest, ok := strings.Cut(rest, " sev:")
	if !ok {
		return finding{}, false
	}
	f.ID = strings.TrimSpace(id)
	sev, rest, ok := strings.Cut(rest, " ")
	if !ok {
		return finding{}, false
	}
	f.Severity = strings.TrimSpace(sev)
	loc, title, _ := strings.Cut(rest, " — ")
	f.Title = strings.TrimSpace(title)
	// The location is <path>:<line>. A path may hold colons of its own, so the
	// line number is the one after the last colon; land writes ":0" for a
	// finding it has no location for, which is no location at all.
	if i := strings.LastIndex(loc, ":"); i >= 0 {
		if n, err := strconv.Atoi(loc[i+1:]); err == nil {
			loc, f.Line = loc[:i], n
		}
	}
	if f.Path = strings.TrimSpace(loc); f.Path == "" {
		f.Line = 0
	}
	return f, true
}

// beadRef recovers the bead id bd renders as a deleted reference
// ("[deleted:hm-wisp-p0g]"): the value in the notes is the id itself, and the
// recovered id is what a later review pins its MR by.
func beadRef(s string) string {
	if inner, ok := strings.CutPrefix(s, "[deleted:"); ok {
		return strings.TrimSuffix(inner, "]")
	}
	return s
}

// noteTitle is the title, in the shape verdicts.go gives a git-note verdict,
// so a bead-note review reads the same way: the om verdict, the score land
// recorded, the most severe finding (or the reason, when a rejection carries
// no findings), and the bead the block sits in.
func noteTitle(root config.Root, nv *noteVerdict) string {
	b := nv.block
	var t strings.Builder
	t.WriteString("om " + b.status())
	if b.hasScore {
		t.WriteString(" " + strconv.FormatFloat(b.score, 'f', -1, 64))
	}
	if subject := noteSubject(b); subject != "" {
		t.WriteString(": " + subject)
	}
	t.WriteString(" — " + root.Name + " " + nv.bead)
	if b.landing {
		return t.String() + " (landed)"
	}
	return t.String() + " (attempt " + strconv.Itoa(b.attempt) + ")"
}

// noteSubject is what the title leads with after the verdict: the most severe
// finding's title (the first of equals, as the git-note renderer picks), the
// reason when a rejection has no findings to lead with, and nothing when
// neither exists.
func noteSubject(b noteBlock) string {
	top := -1
	for i, f := range b.findings {
		if f.Title != "" && (top < 0 || severityRank[f.Severity] > severityRank[b.findings[top].Severity]) {
			top = i
		}
	}
	if top >= 0 {
		subject := b.findings[top].Title
		if more := len(b.findings) - 1; more > 0 {
			subject += fmt.Sprintf(" (+%d more)", more)
		}
		return subject
	}
	return capRunes(b.reason, titleSubjectMax)
}

// titleSubjectMax bounds a reason used as a title, so one rambling rejection
// reason cannot become a paragraph of its own in every listing.
const titleSubjectMax = 140

// capRunes truncates s to n runes, keeping the whole of every rune it keeps.
func capRunes(s string, n int) string {
	if len(s) > n { // bytes, but only as a cheap first cut
		r := []rune(s)
		if len(r) > n {
			return strings.TrimSpace(string(r[:n])) + "…"
		}
	}
	return s
}

// renderNote renders one bead-note block as a verdict document: a header unit,
// the reason, one unit per finding, then the evidence the block carries that
// the header does not.
func renderNote(root config.Root, id string, nv *noteVerdict) model.Document {
	b := nv.block
	title := noteTitle(root, nv)

	type section struct {
		text string
		prov model.Provenance
	}
	secs := []section{{text: noteHeader(b, nv) + "\n"}}
	if b.reason != "" {
		secs = append(secs, section{text: b.reason + "\n", prov: model.Provenance{Field: "reason"}})
	}
	for _, f := range b.findings {
		line := "[" + f.Severity + "] "
		if loc := findingLoc(f); loc != "" {
			line += loc + " — "
		}
		line += f.Title
		if f.Detail != "" {
			line += " — " + f.Detail
		}
		secs = append(secs, section{text: line + "\n", prov: model.Provenance{FindingID: f.ID}})
	}
	if b.unresolved != "" {
		secs = append(secs, section{text: "Unresolved: " + b.unresolved + "\n", prov: model.Provenance{Field: "unresolved"}})
	}
	if b.conflicting != "" {
		secs = append(secs, section{text: "Conflicting: " + b.conflicting + "\n", prov: model.Provenance{Field: "conflicting"}})
	}
	if len(b.gateTail) > 0 {
		var tail strings.Builder
		tail.WriteString("Gate tail:\n")
		for _, line := range b.gateTail {
			tail.WriteString("  | " + line + "\n")
		}
		secs = append(secs, section{text: tail.String(), prov: model.Provenance{Field: "gate_tail"}})
	}
	if b.landing {
		var l strings.Builder
		score := ""
		if b.hasScore {
			score = strconv.FormatFloat(b.score, 'f', 4, 64)
		}
		for _, f := range []struct{ name, value string }{
			{"landed_commit", b.landedCommit}, {"patch_id", b.patchID}, {"base", b.base},
			// The header carries the verdict as one token; the full recorded
			// value is here, because when om did not run the message it left in
			// its place is the review's whole content.
			{"om_verdict", b.omVerdict}, {"om_score", score},
			{"gate_result", b.gateResult}, {"route", b.route}, {"landed_at", b.landedAt},
		} {
			if f.value != "" {
				l.WriteString(f.name + ": " + f.value + "\n")
			}
		}
		if l.Len() > 0 {
			secs = append(secs, section{text: l.String(), prov: model.Provenance{Field: "landing"}})
		}
	}

	var body strings.Builder
	units := make([]model.Unit, 0, len(secs))
	for _, s := range secs {
		body.WriteString(s.text)
		units = append(units, model.Unit{Text: s.text, Provenance: s.prov})
	}

	top, seenSev, seenPath := "", map[string]bool{}, map[string]bool{}
	var paths []string
	for _, f := range b.findings {
		if severityRank[f.Severity] > severityRank[top] {
			top = f.Severity
		}
		if f.Severity != "" {
			seenSev[f.Severity] = true
		}
		if f.Path != "" && !seenPath[f.Path] {
			seenPath[f.Path] = true
			paths = append(paths, f.Path)
		}
	}
	sevs := make([]string, 0, len(seenSev))
	for s := range seenSev {
		sevs = append(sevs, s)
	}
	sort.Slice(sevs, func(i, j int) bool {
		if severityRank[sevs[i]] != severityRank[sevs[j]] {
			return severityRank[sevs[i]] > severityRank[sevs[j]]
		}
		return sevs[i] < sevs[j]
	})
	var labels []string
	for _, s := range sevs {
		labels = append(labels, "severity:"+s)
	}
	// A rejection's failure class (gate, tests, policy, conflict, review…) is
	// what a reader asks next after the verdict, so it is a label the way a
	// git-note verdict's severity and worker are.
	if b.class != "" {
		labels = append(labels, "class:"+b.class)
	}

	d := model.Document{
		Kind: model.KindVerdict, Rig: root.Name, SourceID: id, Title: title, Body: body.String(),
		Metadata: model.Metadata{
			Status: b.status(), Type: top, Labels: labels, Paths: paths,
			PatchID: b.patchID, Beads: []string{nv.bead},
		},
		Provenance: model.Provenance{Rig: root.Name, MR: b.mr, ReviewedSHA: b.head, Commit: b.landedCommit},
		Units:      units,
	}
	if !nv.updated.IsZero() {
		u := nv.updated
		d.SourceUpdatedAt = &u
		d.Metadata.UpdatedAt = u.Format(time.RFC3339)
	}
	meta, _ := json.Marshal(d.Metadata)
	prov, _ := json.Marshal(d.Provenance)
	sum := sha256.Sum256([]byte(d.Title + "\x00" + d.Body + "\x00" + string(meta) + "\x00" + string(prov)))
	d.ContentHash = hex.EncodeToString(sum[:])
	return d
}

// noteHeader opens the body: the verdict, the score, and the references the
// block names, in the " · "-joined shape verdicts.go renders a git note with.
func noteHeader(b noteBlock, nv *noteVerdict) string {
	hdr := []string{"om " + b.status()}
	if b.hasScore {
		hdr = append(hdr, strconv.FormatFloat(b.score, 'f', -1, 64))
	}
	if b.landing {
		if b.landedCommit != "" {
			hdr = append(hdr, "landed "+short(b.landedCommit))
		}
	} else {
		hdr = append(hdr, "attempt "+strconv.Itoa(b.attempt))
	}
	if b.mr != "" {
		hdr = append(hdr, "MR "+b.mr)
	}
	if b.head != "" {
		hdr = append(hdr, "head "+short(b.head))
	}
	if b.branch != "" {
		hdr = append(hdr, "branch "+b.branch)
	}
	if b.target != "" {
		hdr = append(hdr, "target "+b.target)
	}
	hdr = append(hdr, "bead "+nv.bead)
	if !nv.updated.IsZero() {
		hdr = append(hdr, "updated "+nv.updated.Format(time.RFC3339))
	}
	return strings.Join(hdr, " · ")
}

// findingLoc is the "path:line" a finding's location renders as, and "" when
// the finding carries neither.
func findingLoc(f finding) string {
	switch {
	case f.Path != "" && f.Line > 0:
		return f.Path + ":" + strconv.Itoa(f.Line)
	case f.Path != "":
		return f.Path
	case f.Line > 0:
		return ":" + strconv.Itoa(f.Line)
	}
	return ""
}
