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

func (Docs) Name() string     { return "docs" }
func (Docs) Kind() model.Kind { return model.KindDoc }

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
	err := filepath.WalkDir(root.Path, d.walkFunc(root, &out))
	return out, err
}

func (d Docs) walkFunc(root config.Root, out *[]source.Listing) fs.WalkDirFunc {
	return func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if p == root.Path {
				return err // no root means no listing, not an empty one
			}
			return unreadable(p, err)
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
			return unreadable(p, err)
		}
		*out = append(*out, source.Listing{ID: rel, UpdatedAt: info.ModTime().UTC()})
		return nil
	}
}

func unreadable(p string, err error) error {
	if os.IsNotExist(err) {
		return nil
	}
	return &fs.PathError{Op: "read", Path: p, Err: err}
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
	// Units are byte-for-byte slices of body: chunk.Window finds a child by
	// substring match against the body, so a unit carrying text the body does
	// not contain windows the head of the body instead of its section. Every
	// unit starts at its own heading line, the H1 title line included, so
	// heading words are searchable; the title is also prefixed at embed time.
	var units []model.Unit
	start, heading, fence := 0, "", ""
	flush := func(end int) {
		if strings.TrimSpace(body[start:end]) != "" {
			units = append(units, model.Unit{Text: body[start:end], Provenance: model.Provenance{Heading: heading}})
		}
	}
	for off := 0; off < len(body); {
		end := strings.IndexByte(body[off:], '\n')
		if end < 0 {
			end = len(body)
		} else {
			end += off + 1
		}
		line := strings.TrimRight(body[off:end], "\r\n")
		switch {
		case fence != "":
			if strings.HasPrefix(strings.TrimSpace(line), fence) {
				fence = ""
			}
		case strings.HasPrefix(strings.TrimSpace(line), "```") || strings.HasPrefix(strings.TrimSpace(line), "~~~"):
			fence = strings.TrimSpace(line)[:3]
		case strings.HasPrefix(line, "# ") && title == path.Base(rel):
			flush(off)
			title = strings.TrimSpace(line[2:])
			start, heading = off, title
		case strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### "):
			flush(off)
			start, heading = off, strings.TrimSpace(strings.TrimLeft(line, "#"))
		}
		off = end
	}
	flush(len(body))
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
