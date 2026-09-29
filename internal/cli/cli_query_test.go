package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

// seeded is a town whose config points at a database holding testdb.Seed's
// three beads, embedded with the stub model the config names.
func seeded(t *testing.T) {
	t.Helper()
	dsn := testdb.DSN(t)
	s, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	testdb.Seed(t, s)
	s.Close()
	town(t, dsn)
	cfg := map[string]any{}
	b, _ := os.ReadFile(os.Getenv("HM_CONFIG"))
	json.Unmarshal(b, &cfg)
	cfg["embed"] = map[string]any{"provider": "stub", "model": testdb.SeedModel, "dim": testdb.SeedDim}
	b, _ = json.Marshal(cfg)
	os.WriteFile(os.Getenv("HM_CONFIG"), b, 0o644)
}

func TestQueryCLIReturnsHitsAndEmptyIsExit0(t *testing.T) {
	seeded(t)
	var hits []model.Hit
	if code, stderr := runJSON(t, &hits, "query", "dolt", "hang"); code != 0 || len(hits) == 0 || hits[0].ID != "gt-1" {
		t.Fatalf("exit %d %+v %s", code, hits, stderr)
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"query", "--json", "zzz", "nothing"}, &out, &errb); code != 0 || strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("empty result: exit %d stdout %q", code, out.String())
	}
	if code, _ := runJSON(t, &hits, "query", "--status", "open", "--label", "dolt", "dolt"); code != 0 || len(hits) != 1 || hits[0].ID != "gt-3" {
		t.Fatalf("filters: exit %d %+v", code, hits)
	}
	if code, _ := runJSON(t, &hits, "query", "--since", "2027-01-01", "dolt"); code != 0 || len(hits) != 0 {
		t.Fatalf("since: exit %d %+v", code, hits)
	}
}

func TestQueryCLITextOutput(t *testing.T) {
	seeded(t)
	var out, errb bytes.Buffer
	if code := Run([]string{"query", "dolt", "hang"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d %s", code, errb.String())
	}
	for _, want := range []string{"#1 ", "bead gt/gt-1 — Dolt push hang", "field description"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("lacks %q:\n%s", want, out.String())
		}
	}
}

func TestQueryCLIExit2(t *testing.T) {
	seeded(t)
	for _, args := range [][]string{{"query"}, {"query", "--limit", "0", "x"}, {"query", "--since", "yesterday", "x"}, {"query", "--priority", "high", "x"}, {"query", "--bogus", "x"}} {
		if code, _ := runJSON(t, &struct{}{}, args...); code != 2 {
			t.Fatalf("%v: exit %d; want 2", args, code)
		}
	}
}

// A reranker that cannot be reached is an execution error, not an empty
// result.
func TestQueryCLIUnreachableRerankerIsExit2(t *testing.T) {
	seeded(t)
	cfgPath := os.Getenv("HM_CONFIG")
	cfg := map[string]any{}
	b, _ := os.ReadFile(cfgPath)
	json.Unmarshal(b, &cfg)
	cfg["rerank"] = map[string]any{"provider": "llamacpp", "model": "x", "url": "http://127.0.0.1:1"}
	b, _ = json.Marshal(cfg)
	os.WriteFile(filepath.Clean(cfgPath), b, 0o644)
	if code, stderr := runJSON(t, &struct{}{}, "query", "dolt"); code != 2 || !strings.Contains(stderr, "rerank") {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
}

// Seed: gt-2 depends on gt-1 and shares no words with it.
func TestRelatedCLI(t *testing.T) {
	seeded(t)
	var hits []model.Hit
	code, stderr := runJSON(t, &hits, "related", "gt-1")
	if code != 0 || len(hits) == 0 {
		t.Fatalf("exit %d %+v %s", code, hits, stderr)
	}
	v := map[string]string{}
	for _, h := range hits {
		v[h.ID] = h.Via
	}
	if _, self := v["gt-1"]; self || v["gt-2"] != "dep" || v["gt-3"] != "semantic" {
		t.Fatalf("%v", v)
	}
	for _, args := range [][]string{{"related"}, {"related", "a", "b"}, {"related", "gt-404"}, {"related", "--limit", "0", "gt-1"}} {
		if code, _ := runJSON(t, &struct{}{}, args...); code != 2 {
			t.Fatalf("%v: exit %d; want 2", args, code)
		}
	}
}
