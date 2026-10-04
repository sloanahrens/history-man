package query

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/sloanahrens/history-man/internal/model"
)

// Via values on context hits.
const (
	ViaRef  = "ref"  // a bead the change names (branch, messages, --bead): pinned first
	ViaPath = "path" // a verdict or commit on a path the change touches
	ViaBead = "bead" // a verdict or commit that mentions a bead the change names
	ViaMR   = "mr"   // an earlier verdict of an MR the change names (a review follow-up)
	// ViaSemantic ("semantic") is shared with related: similar by text.
)

const (
	// MaxPerKind keeps one kind (usually commits) from filling the answer.
	MaxPerKind = 3
	// MaxRefs is how many named beads are pinned.
	MaxRefs = 2
	// MaxMRVerdicts is how many verdicts of named MRs are pinned, newest first.
	MaxMRVerdicts = 2
	// DefaultMaxChars caps each hit's body; a reviewer prompt holds six.
	DefaultMaxChars = 2000
	// maxQueryText caps the built query; the embedder and reranker see it.
	maxQueryText = 1000
	// maxCandidates bounds the bead-id lookups one patch can cause.
	maxCandidates = 20
)

// PriorFinding is a finding from an earlier review of the same change.
type PriorFinding struct {
	Title string `json:"title"`
	Path  string `json:"path,omitempty"`
}

// ContextInput is a change under review.
type ContextInput struct {
	Patch         []byte   // unified diff or mbox (git format-patch); required
	Beads         []string // bead ids named explicitly (--bead)
	Branch        string   // e.g. polecat/<worker>/<bead>+<nonce>
	Messages      []string // commit messages of the change
	Commits       []string // the change's own commit shas: never returned as history
	PriorFindings []PriorFinding
	MaxChars      int // body cap per hit in bytes (never splitting a rune); 0 means DefaultMaxChars
}

// ContextQuery is what Context searched for, reported so a caller can see
// why the hits came back.
//
// Beads are every named id the store holds (all of them filter the bead
// search; at most MaxRefs are pinned). An empty PatchID means git could not
// read the patch as a diff, so no verdict was excluded as the same patch.
type ContextQuery struct {
	Text          string   `json:"text"`
	Paths         []string `json:"paths"`
	Beads         []string `json:"beads"`
	MRs           []string `json:"mrs"` // named merge-request ids (e.g. gt-wisp-sch5) whose verdicts were pinned
	FindingTitles []string `json:"finding_titles"`
	PatchID       string   `json:"patch_id"`
}

type ContextResult struct {
	Query ContextQuery `json:"query"`
	Hits  []model.Hit  `json:"hits"`
}

// Context returns up to limit parents related to a change: the beads it
// names (pinned, Via ref), verdicts and commits on the paths it touches
// (Via path), and whatever else the built query finds (Via semantic).
// Verdicts on this exact patch are excluded: a re-review of the same diff
// is meant to be an independent measurement, not anchored on the last one.
func Context(ctx context.Context, d Deps, in ContextInput, limit int) (ContextResult, error) {
	res := ContextResult{Hits: []model.Hit{}}
	if len(bytes.TrimSpace(in.Patch)) == 0 {
		return res, fmt.Errorf("empty patch")
	}
	maxChars := in.MaxChars
	if maxChars <= 0 {
		maxChars = DefaultMaxChars
	}
	p := parsePatch(in.Patch)
	pid, err := patchID(ctx, in.Patch)
	if err != nil {
		return res, err
	}
	messages := append(append([]string(nil), in.Messages...), p.subjects...)

	// Bead ids: only those the store holds count, so a loose match
	// ("read-only") costs a lookup and nothing else.
	var refs []model.Document
	var beads []string
	cands := beadCandidates([]string{in.Branch}, append(append([]string(nil), in.Beads...), messages...))
	if len(cands) > maxCandidates {
		cands = cands[:maxCandidates]
	}
	for _, id := range cands {
		docs, err := d.Store.DocumentsByBead(ctx, id)
		if err != nil {
			return res, err
		}
		if len(docs) == 0 {
			continue
		}
		beads = append(beads, id)
		if len(refs) < MaxRefs {
			refs = append(refs, docs[0])
		}
	}

	var findings []string
	for _, f := range in.PriorFindings {
		if f.Title != "" {
			findings = append(findings, f.Title)
		}
	}
	var parts []string
	for _, r := range refs {
		parts = append(parts, r.Title)
	}
	for _, m := range messages {
		parts = append(parts, firstLine(m))
	}
	parts = append(parts, findings...)
	for _, fp := range p.paths {
		parts = append(parts, path.Base(fp))
	}
	parts = append(parts, p.symbols...)
	text := capRunes(strings.Join(nonEmpty(parts), " "), maxQueryText)

	// MR ids a follow-up names ("addresses gt-wisp-sch5"): that MR's earlier
	// verdicts are exactly the review being answered.
	// The newest verdicts across every named MR are pinned, never one on
	// this same patch; mrs lists the MRs that got a pin.
	var pool []model.Document
	for _, id := range mrCandidates(append([]string{in.Branch}, messages...)) {
		docs, err := d.Store.VerdictsByMR(ctx, id)
		if err != nil {
			return res, err
		}
		for _, v := range docs {
			if pid == "" || v.Metadata.PatchID != pid {
				pool = append(pool, v)
			}
		}
	}
	sort.SliceStable(pool, func(i, j int) bool { return pool[i].Metadata.UpdatedAt > pool[j].Metadata.UpdatedAt })
	if len(pool) > MaxMRVerdicts {
		pool = pool[:MaxMRVerdicts]
	}
	mrVerdicts := pool
	var mrs []string
	for _, v := range mrVerdicts {
		if !slices.Contains(mrs, v.Provenance.MR) {
			mrs = append(mrs, v.Provenance.MR)
		}
	}

	res.Query = ContextQuery{Text: text, Paths: orEmpty(p.paths), Beads: orEmpty(beads), MRs: orEmpty(mrs), FindingTitles: orEmpty(findings), PatchID: pid}

	var exclude []string
	if pid != "" {
		exclude = []string{pid}
	}
	// Each search labels its hits; a document found by more than one keeps
	// its best score and the most specific label (path, then bead, then
	// semantic), whichever search scored it higher.
	history := []string{string(model.KindVerdict), string(model.KindCommit)}
	searches := []struct {
		via string
		f   model.Filter
		run bool
	}{
		{ViaPath, model.Filter{Kinds: history, Paths: p.paths, ExcludePatchIDs: exclude}, len(p.paths) > 0},
		{ViaBead, model.Filter{Kinds: history, Beads: beads, ExcludePatchIDs: exclude}, len(beads) > 0},
		{ViaSemantic, model.Filter{ExcludePatchIDs: exclude}, true},
	}
	byKey := map[string]int{}
	var found []model.Hit
	for _, s := range searches {
		if text == "" || !s.run {
			continue
		}
		hits, err := Query(ctx, d, text, s.f, limit)
		if err != nil {
			return res, err
		}
		for _, h := range hits {
			k := hitKey(h)
			i, ok := byKey[k]
			if !ok {
				h.Via = s.via
				byKey[k] = len(found)
				found = append(found, h)
				continue
			}
			if h.Score > found[i].Score {
				found[i].Score = h.Score
			}
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].Score > found[j].Score })

	seen := map[string]bool{}
	for _, sha := range in.Commits {
		// Once a change lands, its own commits are in the store; they are
		// the change, not its history.
		seen[string(model.KindCommit)+"\x00"+sha] = true
	}
	perKind := map[model.Kind]int{}
	take := func(h model.Hit) {
		key := hitKey(h)
		// A commit document's id is its full sha (the commits source's %H),
		// the same form --range reports.
		if seen[key] || (h.Kind == model.KindCommit && seen[string(model.KindCommit)+"\x00"+h.ID]) || perKind[h.Kind] >= MaxPerKind || len(res.Hits) >= limit {
			return
		}
		seen[key] = true
		perKind[h.Kind]++
		h.Body, h.Truncated = capBody(h.Body, maxChars, h.Truncated)
		h.Rank = len(res.Hits) + 1
		res.Hits = append(res.Hits, h)
	}
	for _, r := range refs {
		take(model.Hit{Kind: r.Kind, Rig: r.Rig, ID: r.SourceID, Title: r.Title, Body: r.Body,
			Provenance: r.Provenance, Via: ViaRef, Synthetic: true})
	}
	for _, v := range mrVerdicts {
		take(model.Hit{Kind: v.Kind, Rig: v.Rig, ID: v.SourceID, Title: v.Title, Body: v.Body,
			Provenance: v.Provenance, Via: ViaMR, Synthetic: true})
	}
	for _, h := range found {
		take(h)
	}
	return res, nil
}

func hitKey(h model.Hit) string { return string(h.Kind) + "\x00" + h.Rig + "\x00" + h.ID }

// patch is what parsePatch extracts from a diff.
type patch struct {
	paths    []string // every path the diff names, old and new, in order
	symbols  []string // enclosing function names from hunk headers
	subjects []string // mbox Subject: lines, [PATCH n/m] stripped
}

var (
	symbolRe  = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	declRe    = regexp.MustCompile(`\b(?:class|type|struct|interface|def|func|fn)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	keywords  = map[string]bool{"func": true, "if": true, "for": true, "while": true, "switch": true, "def": true, "function": true, "return": true}
	patchTag  = regexp.MustCompile(`^\[[^\]]*\]\s*`)
	beadIDRe  = regexp.MustCompile(`\b[a-z]{2,10}-[a-z0-9]{1,8}(?:\.[0-9]+)?\b`)
	gitPathRe = regexp.MustCompile(`^diff --git a/(.+) b/(.+)$`)
)

// parsePatch reads paths from file headers only (never from hunk bodies,
// where "--- a/x" may be a removed line), function names from hunk
// headers, and subjects from an mbox preamble.
func parsePatch(b []byte) patch {
	var p patch
	seen := map[string]bool{}
	addPath := func(s string) {
		if s != "" && s != "/dev/null" && !seen[s] {
			seen[s] = true
			p.paths = append(p.paths, s)
		}
	}
	seenSym := map[string]bool{}
	inHunk, inDiff := false, false
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			inDiff, inHunk = true, false
			if m := gitPathRe.FindStringSubmatch(line); m != nil {
				addPath(m[1])
				addPath(m[2])
			}
		case !inDiff && strings.HasPrefix(line, "Subject: "):
			if s := patchTag.ReplaceAllString(strings.TrimPrefix(line, "Subject: "), ""); s != "" {
				p.subjects = append(p.subjects, s)
			}
		case strings.HasPrefix(line, "@@"):
			inDiff, inHunk = true, true
			if i := strings.Index(line[2:], "@@"); i >= 0 {
				if s := symbolOf(line[2+i+2:]); s != "" && !seenSym[s] {
					seenSym[s] = true
					p.symbols = append(p.symbols, s)
				}
			}
		case !inHunk && (strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ")):
			inDiff = true
			f := strings.TrimSpace(line[4:])
			if i := strings.IndexByte(f, '\t'); i >= 0 {
				f = f[:i] // a timestamp after the name (plain diff -u)
			}
			if strings.HasPrefix(f, "a/") || strings.HasPrefix(f, "b/") {
				f = f[2:]
			}
			addPath(f)
		}
	}
	return p
}

// symbolOf names the function or type a hunk header's context line opens.
func symbolOf(s string) string {
	for _, m := range symbolRe.FindAllStringSubmatch(s, -1) {
		if !keywords[m[1]] {
			return m[1]
		}
	}
	if m := declRe.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

var mrIDRe = regexp.MustCompile(`\b[a-z]{2,10}-wisp-[a-z0-9]{2,8}\b`)

// mrCandidates returns the distinct merge-request ids (wisp ids) in texts,
// in order; callers keep those some verdict carries.
func mrCandidates(texts []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range texts {
		for _, m := range mrIDRe.FindAllString(s, -1) {
			if !seen[m] && len(out) < maxCandidates {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out
}

// beadCandidates returns the distinct bead-shaped ids in branches then
// texts, in order. They are candidates: callers keep those the store holds.
func beadCandidates(branches, texts []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range append(append([]string(nil), branches...), texts...) {
		for _, m := range beadIDRe.FindAllString(s, -1) {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out
}

// patchID is git patch-id --stable over the patch, as om computes it for a
// review (git diff base..head | git patch-id --stable). A patch git reads
// but finds no diff in, or rejects, yields "" (nothing excluded; the query
// reports it); git itself missing or killed is an error.
func patchID(ctx context.Context, b []byte) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "patch-id", "--stable")
	cmd.Stdin = bytes.NewReader(b)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("git patch-id: %w", err)
	}
	if f := strings.Fields(string(out)); len(f) > 0 {
		return f[0], nil
	}
	return "", nil
}

func capBody(body string, n int, truncated bool) (string, bool) {
	if len(body) <= n {
		return body, truncated
	}
	return capRunes(body, n) + "…", true
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func nonEmpty(ss []string) []string {
	out := ss[:0:0]
	for _, s := range ss {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func orEmpty(ss []string) []string {
	if ss == nil {
		return []string{}
	}
	return ss
}
