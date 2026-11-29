// Package commits ingests commit messages from each repo's history: one
// document per non-merge commit reachable from the repo's upstream ref.
// hm reads the root's git data — a rig's shared bare .repo.git, which the
// town keeps current, not the mayor/rig clone nobody fetches — and never
// fetches or writes.
package commits

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/source"
	"github.com/sloanahrens/history-man/internal/source/beadref"
)

// DefaultSkip matches subjects that carry no history: checkpoints,
// autosquash fixups, merge and landing records.
var DefaultSkip = []*regexp.Regexp{
	regexp.MustCompile(`^(WIP|wip)\b`),
	regexp.MustCompile(`^(fixup|squash)! `),
	regexp.MustCompile(`^Merge `),
	regexp.MustCompile(`^land: `),
}

// refsFor names the refs tried in order; the first that resolves is the
// listed history. origin/HEAD is what the repository believes upstream is,
// independent of whatever branch is checked out.
//
// A root with a GitDir is a rig's shared bare .repo.git, whose own HEAD
// still points at the main the town made it from, months old. Reading HEAD
// there would index that stale history after an origin/main prune or a
// renamed default branch, so a GitDir root reads only origin's refs and a
// missing origin/main is the "no history" error. A root without a GitDir is
// a plain clone at Path, where HEAD is its checked-out work and a fair last
// resort.
func refsFor(root config.Root) []string {
	if root.GitDir != "" {
		return []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main"}
	}
	return []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "HEAD"}
}

const (
	bodyCap     = 64 * 1024 // bodies longer than this are truncated ...
	bodyKeep    = 8000      // ... to this many bytes
	truncMarker = "\n[… commit body truncated]"
	fileLineCap = 50  // paths named in the body's files: line
	pathCap     = 200 // paths kept in metadata and provenance
)

// Commits is a pointer source: it caches each root's parsed log from List
// so the run's Fetches spawn no process. Every List re-reads the log, so a
// long-lived value never serves a stale history to a new run.
type Commits struct {
	GIT      string           // git binary; "" means "git"
	Prefixes []string         // bead id prefixes worth recording
	Skip     []*regexp.Regexp // subject filters; nil means DefaultSkip

	mu    sync.Mutex
	cache map[string]map[string]commit // root key -> sha -> commit
}

type commit struct {
	sha     string
	at      time.Time
	subject string
	body    string
	paths   []string
}

func (*Commits) Name() string     { return "commits" }
func (*Commits) Kind() model.Kind { return model.KindCommit }

// ReadsGit reports that the source reads the root's git history.
func (*Commits) ReadsGit() bool { return true }

func (c *Commits) bin() string {
	if c.GIT == "" {
		return "git"
	}
	return c.GIT
}

// key identifies a root by what is read from it: the same commit history
// is cached for one read location, not shared with a root that reads
// somewhere else.
func key(root config.Root) string { return root.Name + "\x00" + where(root) }

// locate points git at the root's data: the bare .repo.git a rig has (or
// the clone's own .git), which config.Roots resolves and the town keeps
// current. A root built without a GitDir is read from its clone at Path —
// the older behaviour, for a caller that passes a plain working tree.
func locate(root config.Root) []string {
	if root.GitDir != "" {
		return []string{"--git-dir", root.GitDir}
	}
	return []string{"-C", root.Path}
}

// where names the git data locate points at, for error messages.
func where(root config.Root) string {
	if root.GitDir != "" {
		return root.GitDir
	}
	return root.Path
}

func (c *Commits) run(ctx context.Context, root config.Root, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, c.bin(), append(locate(root), args...)...)
	// Reading must not even refresh the index: a sync must never write to
	// a clone other agents are using.
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s in %s: %w: %s", subcommand(args), where(root), err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// subcommand names the git command in args for error messages, past any
// leading "-c key=value" options.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return "?"
}

func (c *Commits) ref(ctx context.Context, root config.Root) (string, error) {
	tried := refsFor(root)
	var last error
	for _, r := range tried {
		out, err := c.run(ctx, root, "rev-parse", "--verify", "--quiet", r+"^{commit}")
		if err == nil {
			return strings.TrimSpace(string(out)), nil
		}
		last = err
	}
	return "", fmt.Errorf("no history to read (tried %s): %w", strings.Join(tried, ", "), last)
}

func (c *Commits) load(ctx context.Context, root config.Root) (map[string]commit, error) {
	ref, err := c.ref(ctx, root)
	if err != nil {
		return nil, err
	}
	raw, err := c.run(ctx, root, "-c", "log.showSignature=false", "log", "--no-merges", "--no-renames", "--no-color",
		"-z", "--format=%x1e%H%x1f%ct%x1f%s%x1f%b%x1f", "--name-only", ref)
	if err != nil {
		return nil, err
	}
	all, err := parse(raw)
	if err != nil {
		return nil, fmt.Errorf("git log in %s: %w", where(root), err)
	}
	skip := c.Skip
	if skip == nil {
		skip = DefaultSkip
	}
	out := make(map[string]commit, len(all))
	for _, cm := range all {
		if !skipped(cm, skip) {
			out[cm.sha] = cm
		}
	}
	return out, nil
}

// parse reads records of "\x1e sha \x1f ctime \x1f subject \x1f body \x1f"
// followed by NUL-terminated paths (-z --name-only).
func parse(raw []byte) ([]commit, error) {
	var out []commit
	for _, rec := range strings.Split(string(raw), "\x1e") {
		if rec == "" {
			continue
		}
		f := strings.SplitN(rec, "\x1f", 5)
		if len(f) != 5 || len(f[0]) < 40 {
			return nil, fmt.Errorf("malformed record %.80q", rec)
		}
		secs, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("commit %s: bad committer time %q", f[0], f[1])
		}
		cm := commit{sha: f[0], at: time.Unix(secs, 0).UTC(), subject: f[2], body: strings.TrimSpace(f[3])}
		for _, p := range strings.Split(f[4], "\x00") {
			if p = strings.Trim(p, "\n"); p != "" {
				cm.paths = append(cm.paths, p)
			}
		}
		out = append(out, cm)
	}
	return out, nil
}

func skipped(cm commit, skip []*regexp.Regexp) bool {
	for _, re := range skip {
		if re.MatchString(cm.subject) {
			return true
		}
	}
	if len(cm.paths) == 0 {
		return false
	}
	for _, p := range cm.paths {
		if !strings.HasPrefix(p, ".beads/") {
			return false
		}
	}
	return true // bookkeeping only: beads exports and backups
}

// List runs the root's one git log and caches it for Fetch. The listing is
// the whole reachable history, so a rewritten-away sha drops out of it.
func (c *Commits) List(ctx context.Context, root config.Root) ([]source.Listing, error) {
	byID, err := c.load(ctx, root)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.cache == nil {
		c.cache = map[string]map[string]commit{}
	}
	c.cache[key(root)] = byID
	c.mu.Unlock()
	out := make([]source.Listing, 0, len(byID))
	for _, cm := range byID {
		out = append(out, source.Listing{ID: cm.sha, UpdatedAt: cm.at})
	}
	return out, nil
}

func (c *Commits) Fetch(ctx context.Context, root config.Root, sha string) (model.Document, error) {
	c.mu.Lock()
	byID, ok := c.cache[key(root)]
	c.mu.Unlock()
	if !ok {
		// Fetch without a List this process: read the log once and keep it.
		if _, err := c.List(ctx, root); err != nil {
			return model.Document{}, err
		}
		c.mu.Lock()
		byID = c.cache[key(root)]
		c.mu.Unlock()
	}
	cm, ok := byID[sha]
	if !ok {
		return model.Document{}, fmt.Errorf("commit %s is not in the listed history of %s", sha, root.Name)
	}
	return c.render(root, cm), nil
}

func (c *Commits) render(root config.Root, cm commit) model.Document {
	body := cm.body
	if len(body) > bodyCap {
		cut := bodyKeep
		for cut > 0 && !utf8.RuneStart(body[cut]) {
			cut--
		}
		body = body[:cut] + truncMarker
	}
	var b strings.Builder
	b.WriteString(cm.subject)
	if body != "" {
		b.WriteString("\n\n" + body)
	}
	if len(cm.paths) > 0 {
		shown := cm.paths
		if len(shown) > fileLineCap {
			shown = shown[:fileLineCap]
		}
		b.WriteString("\n\nfiles: " + strings.Join(shown, ", "))
		if n := len(cm.paths) - len(shown); n > 0 {
			fmt.Fprintf(&b, ", … (+%d more)", n)
		}
	}
	text := b.String()
	paths := cm.paths
	if len(paths) > pathCap {
		paths = paths[:pathCap]
	}
	beads := beadref.IDs(cm.subject+"\n"+body, beadref.Set(c.Prefixes))
	sum := sha256.Sum256([]byte(text + "\x00" + strings.Join(beads, ",")))
	at := cm.at
	return model.Document{
		Kind: model.KindCommit, Rig: root.Name, SourceID: cm.sha, Title: cm.subject, Body: text,
		Metadata:        model.Metadata{Paths: paths, Beads: beads, UpdatedAt: at.Format(time.RFC3339)},
		Provenance:      model.Provenance{Repo: root.Name, SHA: cm.sha, Paths: paths},
		ContentHash:     hex.EncodeToString(sum[:]),
		SourceUpdatedAt: &at,
		Units:           []model.Unit{{Text: text}},
	}
}
