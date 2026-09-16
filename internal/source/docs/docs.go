// Package docs ingests markdown from each repo: docs/**, CONTEXT.md, and
// anything else the configured globs name.
package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/source"
)

type Docs struct{ Globs []string }

func (Docs) Name() string { return "docs" }

// match implements "dir/**/*.md" (any depth under dir) and plain globs.
func (d Docs) match(rel string) bool {
	for _, g := range d.Globs {
		if i := strings.Index(g, "**/"); i >= 0 {
			prefix, suffix := g[:i], g[i+3:]
			if strings.HasPrefix(rel, prefix) {
				if ok, _ := path.Match(suffix, path.Base(rel)); ok {
					return true
				}
			}
			continue
		}
		if ok, _ := path.Match(g, rel); ok {
			return true
		}
	}
	return false
}

func (d Docs) List(_ context.Context, root config.Root) ([]source.Listing, error) {
	var out []source.Listing
	err := filepath.WalkDir(root.Path, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable subtree: skip, never abort the rig
		}
		if e.IsDir() {
			if e.Name() == ".git" || e.Name() == "node_modules" || e.Name() == ".worktrees" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root.Path, p)
		rel = filepath.ToSlash(rel)
		if !d.match(rel) {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return nil
		}
		out = append(out, source.Listing{ID: rel, UpdatedAt: info.ModTime().UTC()})
		return nil
	})
	return out, err
}

func headCommit(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (d Docs) Fetch(_ context.Context, root config.Root, rel string) (model.Document, error) {
	full := filepath.Join(root.Path, filepath.FromSlash(rel))
	st, err := os.Stat(full)
	if err != nil {
		return model.Document{}, err
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return model.Document{}, err
	}
	body := string(b)
	mtime := st.ModTime().UTC()
	title := path.Base(rel)
	var units []model.Unit
	cur := model.Unit{Provenance: model.Provenance{}}
	flush := func() {
		if strings.TrimSpace(cur.Text) != "" {
			units = append(units, cur)
		}
	}
	for _, line := range strings.Split(body, "\n") {
		switch {
		case strings.HasPrefix(line, "# ") && title == path.Base(rel):
			title = strings.TrimSpace(line[2:])
			flush()
			cur = model.Unit{Provenance: model.Provenance{Heading: title}}
		case strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### "):
			flush()
			h := strings.TrimSpace(strings.TrimLeft(line, "#"))
			cur = model.Unit{Text: title + " / " + h + "\n", Provenance: model.Provenance{Heading: h}}
		default:
			cur.Text += line + "\n"
		}
	}
	flush()
	if len(units) == 0 {
		units = []model.Unit{{Text: body, Provenance: model.Provenance{Heading: title}}}
	}
	sum := sha256.Sum256(b)
	return model.Document{
		Kind: model.KindDoc, Rig: root.Name, SourceID: rel, Title: title, Body: body,
		Metadata:        model.Metadata{Paths: []string{rel}, UpdatedAt: mtime.Format(time.RFC3339)},
		Provenance:      model.Provenance{Repo: root.Name, Path: rel, Commit: headCommit(root.Path)},
		ContentHash:     hex.EncodeToString(sum[:]),
		SourceUpdatedAt: &mtime,
		Units:           units,
	}, nil
}
