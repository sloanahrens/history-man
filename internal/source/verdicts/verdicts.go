// Package verdicts ingests om review verdicts from the two places gastown
// records them: the git notes the refinery wrote under refs/notes/om, and the
// MERGE REJECTION / LANDING RECORD blocks the landing worker appends to a work
// bead's notes (see notes.go). It reads the root's git dir and the root's bd —
// never fetches, never writes, and never reads
// refs/notes/quality-review-om (the plugin's private copy).
package verdicts

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/source/beadref"
	"github.com/sloanahrens/history-man/internal/source/beads"
)

// Verdicts is the verdict source. One value serves one run: List reads every
// note of a root with one `notes list` and one `cat-file --batch`, and every
// work bead's notes with one `bd list`, and the parsed verdicts are cached so
// Fetch spawns nothing.
type Verdicts struct {
	Git      string    // git binary; "git" when empty
	Prefixes []string  // bead id prefixes worth recording (see beadref)
	Log      io.Writer // where skipped notes are reported; discarded when nil
	// BD is the bd the work-bead notes are read through. It is set explicitly
	// because empty means this source reads the git notes only — what the
	// tests that predate bead notes construct. deps.go always sets it, so a
	// deployed source never quietly stops seeing the reviews land records: an
	// id a listing omits is tombstoned.
	BD string
	// Listings is the bead listing the beads source already read for this run;
	// nil reads each rig's listing itself.
	Listings *beads.Listings

	mu     sync.Mutex
	cache  map[string]map[string]*verdict     // git dir → source id → git-note verdict
	notes  map[string]map[string]*noteVerdict // git dir → source id → bead-note verdict
	counts map[string]listCounts              // git dir → what the last listing read
}

type listCounts struct {
	beadsListed, beadsWithNotes, beadsWithReview int
}

func (*Verdicts) Name() string     { return "verdicts" }
func (*Verdicts) Kind() model.Kind { return model.KindVerdict }

// ReadsGit reports that the source reads the root's git notes.
func (*Verdicts) ReadsGit() bool { return true }

// note is the subset of gastown's editorial.Note that hm renders. Unknown
// fields are ignored; reviewed_at is a string so one malformed time costs the
// note its time, not the note.
type note struct {
	Rig           string    `json:"rig"`
	MR            string    `json:"mr"`
	Worker        string    `json:"worker"`
	BaseSHA       string    `json:"base_sha"`
	HeadSHA       string    `json:"head_sha"`
	PatchID       string    `json:"patch_id"`
	Score         float64   `json:"score"`
	Verdict       string    `json:"verdict"`
	Findings      []finding `json:"findings"`
	FindingsCount int       `json:"findings_count"`
	PriorFindings struct {
		Resolved   []string `json:"resolved"`
		Unresolved []string `json:"unresolved"`
		Regressed  []string `json:"regressed"`
	} `json:"prior_findings"`
	ReviewedAt string `json:"reviewed_at"`
	Backfill   bool   `json:"backfill"`
}

type finding struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
}

// verdict is one deduplicated review: the chosen note plus every commit a
// copy of it is attached to.
type verdict struct {
	note    note
	beads   []string  // bead ids its reviewed head's and landed commit's messages name
	updated time.Time // latest reviewed_at across the copies; zero when none has one
	commit  string    // an annotated commit reachable from the ref, if any
}

func (v *Verdicts) bin() string {
	if v.Git == "" {
		return "git"
	}
	return v.Git
}

func (v *Verdicts) logf(format string, args ...any) {
	if v.Log != nil {
		fmt.Fprintf(v.Log, format, args...)
	}
}

func (v *Verdicts) git(ctx context.Context, root config.Root, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, v.bin(), append([]string{"--git-dir", root.GitDir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), root.GitDir, err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// List is every verdict of the root: the git notes, plus the reviews land
// recorded on work beads. A review both stores hold is listed once — from the
// git note, which carries the findings' ids, the prior-findings ledger and the
// patch id the bead block does not.
func (v *Verdicts) List(ctx context.Context, root config.Root) ([]source.Listing, error) {
	byID, err := v.load(ctx, root)
	if err != nil {
		return nil, err
	}
	notes, err := v.loadNotes(ctx, root)
	if err != nil {
		return nil, err
	}
	out := make([]source.Listing, 0, len(byID)+len(notes))
	for id, vd := range byID {
		out = append(out, source.Listing{ID: id, UpdatedAt: vd.updated})
	}
	for id, nv := range notes {
		if noted, dup := notedReview(byID, id, nv.block); dup {
			v.logf("verdicts %s: %s: the git note holds review %s; the bead block is not listed\n", root.Name, nv.bead, noted)
			continue
		}
		out = append(out, source.Listing{ID: id, UpdatedAt: nv.updated})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Explain reports the last listing of root as counts, never note text.
func (v *Verdicts) Explain(root config.Root) string {
	v.mu.Lock()
	c, ok := v.counts[root.GitDir]
	gitNotes := len(v.cache[root.GitDir])
	v.mu.Unlock()
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d beads listed, %d with notes, %d with review blocks, %d git-note verdicts",
		c.beadsListed, c.beadsWithNotes, c.beadsWithReview, gitNotes)
}

// notedReview is the git-note verdict holding the same review as a bead block
// whose own id is id, if there is one: the same document id (noteBlock.id), a
// block that read the head the note reviewed — a review has one head, so that
// is the same review however the two records name each other — or, for a
// rejection land wrote before it recorded a Head, the MR it names and the ids
// of the findings it reports, which om derives from each finding's content.
func notedReview(byID map[string]*verdict, id string, b noteBlock) (string, bool) {
	if _, dup := byID[id]; dup {
		return id, true
	}
	for gitID, vd := range byID {
		if b.head != "" && vd.note.HeadSHA == b.head {
			return gitID, true
		}
	}
	if b.mr == "" || len(b.findings) == 0 {
		return "", false
	}
	want := reviewKey(b.mr, b.findings)
	for gitID, vd := range byID {
		if vd.note.MR == b.mr && len(vd.note.Findings) > 0 && reviewKey(vd.note.MR, vd.note.Findings) == want {
			return gitID, true
		}
	}
	return "", false
}

// reviewKey identifies one review: the MR it reviewed, and the ids om derives
// from each finding's content. Two records sharing a key are one review.
func reviewKey(mr string, findings []finding) string {
	ids := make([]string, 0, len(findings))
	for _, f := range findings {
		ids = append(ids, f.ID)
	}
	sort.Strings(ids)
	return mr + "\x00" + strings.Join(ids, ",")
}

func (v *Verdicts) Fetch(ctx context.Context, root config.Root, id string) (model.Document, error) {
	v.mu.Lock()
	byID, loaded := v.cache[root.GitDir]
	notes, notesLoaded := v.notes[root.GitDir]
	v.mu.Unlock()
	if !loaded {
		var err error
		if byID, err = v.load(ctx, root); err != nil {
			return model.Document{}, err
		}
	}
	if !notesLoaded && v.BD != "" {
		var err error
		if notes, err = v.loadNotes(ctx, root); err != nil {
			return model.Document{}, err
		}
	}
	if vd, ok := byID[id]; ok {
		return render(root, id, vd), nil
	}
	if nv, ok := notes[id]; ok {
		return renderNote(root, id, nv), nil
	}
	return model.Document{}, fmt.Errorf("verdict %s: no such note in %s", id, root.GitDir)
}

// load reads every om note of the root and replaces the cached set: a
// listing is always read fresh, and the fetches after it use what it read.
func (v *Verdicts) load(ctx context.Context, root config.Root) (map[string]*verdict, error) {
	raw, err := v.git(ctx, root, nil, "notes", "--ref=om", "list")
	if err != nil {
		return nil, err
	}
	type pair struct{ blob, commit string }
	var pairs []pair
	var blobs []string
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		pairs = append(pairs, pair{f[0], f[1]})
		if !seen[f[0]] { // copies share a blob; read it once
			seen[f[0]] = true
			blobs = append(blobs, f[0])
		}
	}
	byID := map[string]*verdict{}
	if len(pairs) > 0 {
		contents, err := v.catFile(ctx, root, blobs)
		if err != nil {
			return nil, err
		}
		groups := map[string][]candidate{}
		for _, p := range pairs {
			n, err := parse(contents[p.blob])
			if err != nil {
				v.logf("verdicts %s: skipping note on %s: %v\n", root.Name, p.commit, err)
				continue
			}
			if len(n.Findings) == 0 {
				// A clean review has nothing to retrieve. A note that counts
				// findings but lists none (written before findings were
				// recorded) has nothing either, but say so.
				if n.FindingsCount > 0 {
					v.logf("verdicts %s: skipping note on %s: %d findings counted, none recorded\n", root.Name, p.commit, n.FindingsCount)
				}
				continue
			}
			if n.HeadSHA == "" {
				n.HeadSHA = p.commit // a pre-schema note sits on the head it reviewed
			}
			key := n.MR
			if key == "" {
				key = "landed"
			}
			id := key + ":" + n.HeadSHA
			groups[id] = append(groups[id], candidate{n: n, commit: p.commit, reviewed: parseTime(n.ReviewedAt)})
		}
		var reach map[string]bool
		if len(groups) > 0 {
			reach = v.reachable(ctx, root)
		}
		for id, cs := range groups {
			byID[id] = choose(cs, reach)
		}
		if err := v.addBeads(ctx, root, byID); err != nil {
			return nil, err
		}
	}
	v.mu.Lock()
	if v.cache == nil {
		v.cache = map[string]map[string]*verdict{}
	}
	v.cache[root.GitDir] = byID
	v.mu.Unlock()
	return byID, nil
}

// catFile reads every blob with one `git cat-file --batch`.
func (v *Verdicts) catFile(ctx context.Context, root config.Root, blobs []string) (map[string][]byte, error) {
	raw, err := v.git(ctx, root, strings.NewReader(strings.Join(blobs, "\n")+"\n"), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(blobs))
	r := bufio.NewReader(bytes.NewReader(raw))
	for {
		hdr, err := r.ReadString('\n')
		if err == io.EOF {
			if hdr != "" {
				return nil, fmt.Errorf("cat-file: truncated header %q", hdr)
			}
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		f := strings.Fields(hdr)
		if len(f) != 3 {
			continue // "<sha> missing": the note is gone; it parses as empty
		}
		size, err := strconv.Atoi(f[2])
		if err != nil {
			return nil, fmt.Errorf("cat-file header %q: %w", hdr, err)
		}
		body := make([]byte, size+1) // content plus its trailing newline
		if _, err := io.ReadFull(r, body); err != nil {
			return nil, fmt.Errorf("cat-file %s: %w", f[0], err)
		}
		out[f[0]] = body[:size]
	}
}

// reachable is every commit on the first ref that resolves, in the order
// the commit source uses: origin/HEAD, origin/main, HEAD. It only decides
// which copy provenance names, so a failure is logged, not fatal.
func (v *Verdicts) reachable(ctx context.Context, root config.Root) map[string]bool {
	for _, ref := range []string{"origin/HEAD", "origin/main", "HEAD"} {
		raw, err := v.git(ctx, root, nil, "rev-list", "--ignore-missing", ref)
		if err != nil {
			v.logf("verdicts %s: %v\n", root.Name, err)
			continue // try the next ref
		}
		if len(raw) == 0 {
			continue // ref absent
		}
		set := map[string]bool{}
		for _, sha := range strings.Fields(string(raw)) {
			set[sha] = true
		}
		return set
	}
	return nil
}

type candidate struct {
	n        note
	commit   string
	reviewed time.Time
}

// choose picks the copy to render: first-hand over backfill, then the latest
// review, then the lowest commit sha so the choice is stable. Provenance
// names a reachable copy — the chosen one when it is reachable.
func choose(cs []candidate, reach map[string]bool) *verdict {
	sort.Slice(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if a.n.Backfill != b.n.Backfill {
			return !a.n.Backfill
		}
		if !a.reviewed.Equal(b.reviewed) {
			return a.reviewed.After(b.reviewed)
		}
		return a.commit < b.commit
	})
	vd := &verdict{note: cs[0].n}
	for _, c := range cs {
		if c.reviewed.After(vd.updated) {
			vd.updated = c.reviewed
		}
		if vd.commit == "" && reach[c.commit] {
			vd.commit = c.commit
		}
	}
	return vd
}

func parse(b []byte) (note, error) {
	var n note
	if err := json.Unmarshal(b, &n); err != nil {
		return n, err
	}
	return n, nil
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

var severityRank = map[string]int{"critical": 4, "major": 3, "minor": 2, "info": 1}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// Version is the verdict renderer's version, folded into sync's hashes and
// cursor for this source only; bump it when render changes.
// 2: titles lead with the most severe finding.
// 3: Metadata.Beads from the reviewed head's and landed commit's messages.
// 4: verdicts recorded on work-bead notes are read too (notes.go).
func (*Verdicts) Version() string { return "4" }

// addBeads records, on each verdict, the bead ids its reviewed head's and
// landed commit's messages name (a land commit names its polecat branch's
// bead). One cat-file for every commit; one git no longer has is skipped.
// A failed read fails the listing: sync fetches a verdict again only when
// its reviewed_at moves, so a verdict stored without its beads would stay
// that way; failing keeps the previous cursor and the next run retries.
func (v *Verdicts) addBeads(ctx context.Context, root config.Root, byID map[string]*verdict) error {
	if len(v.Prefixes) == 0 || len(byID) == 0 {
		return nil
	}
	var shas []string
	seen := map[string]bool{}
	for _, vd := range byID {
		for _, s := range []string{vd.note.HeadSHA, vd.commit} {
			if s != "" && !seen[s] {
				seen[s] = true
				shas = append(shas, s)
			}
		}
	}
	sort.Strings(shas)
	objs, err := v.catFile(ctx, root, shas)
	if err != nil {
		return fmt.Errorf("reading commit messages for bead ids: %w", err)
	}
	prefixes := beadref.Set(v.Prefixes)
	for _, vd := range byID {
		var text strings.Builder
		for _, s := range []string{vd.note.HeadSHA, vd.commit} {
			if _, msg, ok := strings.Cut(string(objs[s]), "\n\n"); ok {
				text.WriteString(msg + "\n")
			}
		}
		vd.beads = beadref.IDs(text.String(), prefixes)
	}
	return nil
}

// title leads with the most severe finding's title (the first of equals),
// so a verdict is findable by its subject rather than only by its finding
// lines: "om request_changes 0.4: <finding> (+2 more) — gastown rust".
func title(n note) string {
	score := strconv.FormatFloat(n.Score, 'f', -1, 64)
	who := strings.TrimSpace(n.Rig + " " + n.Worker)
	top := -1
	for i, f := range n.Findings {
		if f.Title != "" && (top < 0 || severityRank[f.Severity] > severityRank[n.Findings[top].Severity]) {
			top = i
		}
	}
	if top < 0 {
		plural := "findings"
		if len(n.Findings) == 1 {
			plural = "finding"
		}
		return fmt.Sprintf("om %s %s — %s (%d %s)", n.Verdict, score, who, len(n.Findings), plural)
	}
	subject := n.Findings[top].Title
	if more := len(n.Findings) - 1; more > 0 {
		subject += fmt.Sprintf(" (+%d more)", more)
	}
	return fmt.Sprintf("om %s %s: %s — %s", n.Verdict, score, subject, who)
}

func render(root config.Root, id string, vd *verdict) model.Document {
	n := vd.note
	rig := n.Rig
	if rig == "" {
		rig = root.Name
	}
	n.Rig = rig
	score := strconv.FormatFloat(n.Score, 'f', -1, 64)
	title := title(n)

	hdr := []string{"om " + n.Verdict + " " + score}
	if n.Worker != "" {
		hdr = append(hdr, "worker "+n.Worker)
	}
	if n.BaseSHA != "" {
		hdr = append(hdr, short(n.BaseSHA)+".."+short(n.HeadSHA))
	} else {
		hdr = append(hdr, "head "+short(n.HeadSHA))
	}
	if n.PatchID != "" {
		hdr = append(hdr, "patch_id "+n.PatchID)
	}
	if n.ReviewedAt != "" {
		hdr = append(hdr, "reviewed "+n.ReviewedAt)
	}
	pf := n.PriorFindings
	if len(pf.Resolved)+len(pf.Unresolved)+len(pf.Regressed) > 0 {
		hdr = append(hdr, fmt.Sprintf("prior findings %d resolved, %d unresolved, %d regressed", len(pf.Resolved), len(pf.Unresolved), len(pf.Regressed)))
	}
	header := strings.Join(hdr, " · ") + "\n"

	units := []model.Unit{{Text: header}}
	var body strings.Builder
	body.WriteString(header)
	top, seenSev, seenPath := "", map[string]bool{}, map[string]bool{}
	var paths []string
	for _, f := range n.Findings {
		loc := f.Path
		if loc != "" && f.Line > 0 {
			loc += ":" + strconv.Itoa(f.Line)
		}
		line := "[" + f.Severity + "] "
		if loc != "" {
			line += loc + " — "
		}
		line += f.Title
		if f.Detail != "" {
			line += " — " + f.Detail
		}
		line += "\n"
		body.WriteString(line)
		units = append(units, model.Unit{Text: line, Provenance: model.Provenance{FindingID: f.ID}})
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
	if n.Worker != "" {
		labels = append(labels, "worker:"+n.Worker)
	}

	d := model.Document{
		Kind: model.KindVerdict, Rig: root.Name, SourceID: id, Title: title, Body: body.String(),
		Metadata: model.Metadata{Status: n.Verdict, Type: top, Labels: labels, Paths: paths, PatchID: n.PatchID, Beads: vd.beads},
		Provenance: model.Provenance{
			Rig: root.Name, MR: n.MR, ReviewedSHA: n.HeadSHA, Commit: vd.commit,
		},
		Units: units,
	}
	if !vd.updated.IsZero() {
		u := vd.updated
		d.SourceUpdatedAt = &u
		d.Metadata.UpdatedAt = u.Format(time.RFC3339)
	}
	// The hash covers everything rendered, provenance included: a copy that
	// lands later changes Commit and must reach the store.
	meta, _ := json.Marshal(d.Metadata)
	prov, _ := json.Marshal(d.Provenance)
	sum := sha256.Sum256([]byte(d.Title + "\x00" + d.Body + "\x00" + string(meta) + "\x00" + string(prov)))
	d.ContentHash = hex.EncodeToString(sum[:])
	return d
}
