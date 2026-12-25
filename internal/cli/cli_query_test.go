package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/gate"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider"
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
	if err := os.WriteFile(os.Getenv("HM_CONFIG"), b, 0o644); err != nil {
		t.Fatal(err)
	}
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
	for _, args := range [][]string{{"query"}, {"query", "--limit", "0", "x"}, {"query", "--since", "yesterday", "x"}, {"query", "--priority", "high", "x"}, {"query", "--priority", "3abc", "x"}, {"query", "--min-score", "lots", "x"}, {"query", "--bogus", "x"}} {
		if code, _ := runJSON(t, &struct{}{}, args...); code != 2 {
			t.Fatalf("%v: exit %d; want 2", args, code)
		}
	}
}

// A reranker that cannot be reached is an execution error, not an empty or
// degraded result: only GPU contention degrades, so a down reranker stays
// visible as exit 2 even though every CLI call has a deadline.
func TestQueryCLIUnreachableRerankerIsExit2(t *testing.T) {
	seeded(t)
	cfgPath := os.Getenv("HM_CONFIG")
	cfg := map[string]any{}
	b, _ := os.ReadFile(cfgPath)
	json.Unmarshal(b, &cfg)
	cfg["rerank"] = map[string]any{"provider": "llamacpp", "model": "x", "url": "http://127.0.0.1:1"}
	b, _ = json.Marshal(cfg)
	if err := os.WriteFile(filepath.Clean(cfgPath), b, 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"query", "dolt"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "rerank") {
		t.Fatalf("exit %d stderr %q", code, errb.String())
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
		// A dep-only neighbour is synthetic; a scored one is not.
		if h.Synthetic != (h.Via == "dep") {
			t.Fatalf("synthetic must track dep-only: %+v", h)
		}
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

// A related call whose embed runs out the deadline is exit 3, not an empty
// or degraded answer.
func TestRelatedCLIBusyIsExit3(t *testing.T) {
	seeded(t)
	slowEmbedTown(t)
	var hits []model.Hit
	if code, stderr := runJSON(t, &hits, "related", "--deadline", "50ms", "gt-1"); code != 3 {
		t.Fatalf("exit %d, want 3; %s", code, stderr)
	}
}

// --min-score overrides config either way: 0 keeps the zero-overlap hits the
// default 0.05 drops; 2 (above any stub score) drops everything.
func TestQueryCLIMinScoreAndIncludeDeleted(t *testing.T) {
	seeded(t)
	var hits []model.Hit
	runJSON(t, &hits, "query", "dolt", "hang")
	base := len(hits)
	if code, _ := runJSON(t, &hits, "query", "--min-score", "0", "dolt", "hang"); code != 0 || len(hits) <= base {
		t.Fatalf("min-score 0: exit %d, %d hits (default gave %d)", code, len(hits), base)
	}
	if code, _ := runJSON(t, &hits, "query", "--min-score", "2", "dolt", "hang"); code != 0 || len(hits) != 0 {
		t.Fatalf("min-score 2: exit %d %+v", code, hits)
	}
	dsn := map[string]any{}
	b, _ := os.ReadFile(os.Getenv("HM_CONFIG"))
	json.Unmarshal(b, &dsn)
	s, err := store.Open(context.Background(), dsn["database_url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Tombstone(context.Background(), model.KindBead, "gt", "gt-1"); err != nil {
		t.Fatal(err)
	}
	for _, h := range func() []model.Hit { runJSON(t, &hits, "query", "dolt", "hang"); return hits }() {
		if h.ID == "gt-1" {
			t.Fatal("tombstoned gt-1 returned without --include-deleted")
		}
	}
	runJSON(t, &hits, "query", "--include-deleted", "dolt", "hang")
	if len(hits) == 0 || hits[0].ID != "gt-1" {
		t.Fatalf("--include-deleted: %+v", hits)
	}
}

func TestRelatedCLIRigFlag(t *testing.T) {
	seeded(t)
	var hits []model.Hit
	if code, stderr := runJSON(t, &hits, "related", "--rig", "gt", "gt-1"); code != 0 {
		t.Fatalf("exit %d %s", code, stderr)
	}
	if code, _ := runJSON(t, &hits, "related", "--rig", "om", "gt-1"); code != 2 {
		t.Fatalf("bead not in that rig: exit %d; want 2", code)
	}
}

func TestEvalCLI(t *testing.T) {
	seeded(t)
	p := filepath.Join(t.TempDir(), "g.jsonl")
	if err := os.WriteFile(p, []byte("{\"query\":\"dolt hang\",\"expected\":[\"gt-1\"]}\n{\"query\":\"witness\",\"expected\":[\"gt-2\",\"gt-9\"]}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"eval", "--golden", p}, &out, &errb); code != 0 || !strings.Contains(out.String(), "mean recall@6 = 0.75 (n=2)") {
		t.Fatalf("exit %d\n%s%s", code, out.String(), errb.String())
	}
	var res struct {
		K          int     `json:"k"`
		MeanRecall float64 `json:"mean_recall"`
		Cases      []struct {
			Recall float64  `json:"recall"`
			Got    []string `json:"got"`
		} `json:"cases"`
	}
	if code, _ := runJSON(t, &res, "eval", "--golden", p); code != 0 || res.K != 6 || res.MeanRecall != 0.75 || len(res.Cases) != 2 || res.Cases[0].Got[0] != "gt:gt-1" {
		t.Fatalf("json: exit %d %+v", code, res)
	}
	empty := filepath.Join(t.TempDir(), "empty.jsonl")
	os.WriteFile(empty, []byte("# only a comment\n"), 0o644)
	for _, args := range [][]string{{"eval", "--golden", filepath.Join(t.TempDir(), "missing")}, {"eval", "--golden", p, "--k", "0"}, {"eval", "extra"}, {"eval", "--golden", empty}} {
		if code, _ := runJSON(t, &struct{}{}, args...); code != 2 {
			t.Fatalf("%v: exit %d; want 2", args, code)
		}
	}
}

// A change case replays a range of the rig's clone through hm context; an
// unknown rig or range is exit 2, not a miss.
func TestEvalCLIChangeCase(t *testing.T) {
	seeded(t)
	var cfg struct {
		TownRoot string `json:"town_root"`
	}
	b, _ := os.ReadFile(os.Getenv("HM_CONFIG"))
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	rig := filepath.Join(cfg.TownRoot, "gt", "mayor", "rig")
	if err := os.WriteFile(filepath.Join(rig, "docs", "a.md"), []byte("# A\n\n## S\n\nwitness\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCommit(t, rig, "witness: stop the idle loop (gt-2)")
	base, head := strings.TrimSpace(gitOut(t, rig, "rev-parse", "HEAD~1")), strings.TrimSpace(gitOut(t, rig, "rev-parse", "HEAD"))
	rng := base + ".." + head
	p := filepath.Join(t.TempDir(), "g.jsonl")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"change":"gt:` + rng + `","expected":["gt:gt-2"]}` + "\n")
	var out, errb bytes.Buffer
	if code := Run([]string{"eval", "--golden", p}, &out, &errb); code != 0 ||
		!strings.Contains(out.String(), "change gt:"+rng) || !strings.Contains(out.String(), "change: mean recall@6 = 1.00 (n=1;") {
		t.Fatalf("exit %d\n%s%s", code, out.String(), errb.String())
	}
	var res struct {
		Cases []struct {
			Query  *string `json:"query"`
			Change string  `json:"change"`
		} `json:"cases"`
		ByType map[string]struct {
			N          int     `json:"n"`
			MeanRecall float64 `json:"mean_recall"`
		} `json:"by_type"`
	}
	if code, _ := runJSON(t, &res, "eval", "--golden", p); code != 0 || len(res.Cases) != 1 || res.Cases[0].Change != "gt:"+rng ||
		res.Cases[0].Query != nil || res.ByType["change"].N != 1 || res.ByType["change"].MeanRecall != 1 {
		t.Fatalf("json: exit %d %+v", code, res)
	}
	missing := strings.Repeat("0", 40)
	for _, bad := range []string{`{"change":"nosuch:` + rng + `","expected":["x"]}`, `{"change":"gt:` + missing + ".." + head + `","expected":["x"]}`} {
		write(bad + "\n")
		if code, _ := runJSON(t, &struct{}{}, "eval", "--golden", p); code != 2 {
			t.Fatalf("%s: exit %d; want 2", bad, code)
		}
	}
}

// --baseline bd shells out to bd per keyword: a stub bd that records its argv
// proves the search/list split (list is widened to closed beads), and a bd that
// prints nothing is a broken bd (exit 2), not a miss.
func TestEvalCLIBaselineBD(t *testing.T) {
	seeded(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "argv.log")
	stub := filepath.Join(dir, "bd")
	script := "#!/bin/sh\necho \"$@\" >> " + log + "\nif [ -n \"$BD_EMPTY\" ]; then exit 0; fi\necho '[{\"id\":\"gt-1\"}]'\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HM_BD", stub)
	p := filepath.Join(dir, "g.jsonl")
	if err := os.WriteFile(p, []byte(`{"query":"dolt hang","expected":["gt:gt-1"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"eval", "--baseline", "bd", "--golden", p}, &out, &errb); code != 0 ||
		!strings.Contains(out.String(), "recall=1.00") || !strings.Contains(out.String(), "4.0 calls") {
		t.Fatalf("exit %d\n%s%s", code, out.String(), errb.String())
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "search dolt --json") || !strings.Contains(string(b), "list --brief --status open,in_progress,blocked,deferred,closed --desc-contains hang") {
		t.Fatalf("argv:\n%s", b)
	}
	if code := Run([]string{"eval", "--baseline", "bogus", "--golden", p}, &out, &errb); code != 2 {
		t.Fatalf("unknown baseline exit %d", code)
	}
	t.Setenv("BD_EMPTY", "1")
	if code := Run([]string{"eval", "--baseline", "bd", "--golden", p}, &out, &errb); code != 2 {
		t.Fatalf("empty bd output exit %d", code)
	}
}

// bd 0.x printed a --json result bare; the bd of be-bxjn wraps it as
// {"schema_version": N, "data": <payload>}. --baseline bd must score a rig the
// same on either, or the baseline silently scores 0 the day the host's bd is
// upgraded. An object that is not a complete envelope, including one with a
// pagination block (a truncated page), is a broken baseline (exit 2), not a
// miss.
func TestEvalCLIBaselineBDAcceptsBothResultShapes(t *testing.T) {
	// --baseline bd reads no store and embeds nothing, so this test needs no
	// database: a town_root with one rig is all config.Roots needs to name the
	// rig the stub bd is asked about.
	townRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(townRoot, "rigs.json"), []byte(`{"rigs":{"gt":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(townRoot, "gt", "mayor", "rig"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, err := json.Marshal(map[string]any{"town_root": townRoot, "extra_repos": []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "config.json"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HM_CONFIG", filepath.Join(townRoot, "config.json"))
	dir := t.TempDir()
	out := filepath.Join(dir, "bd.json")
	stub := filepath.Join(dir, "bd")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ncat \"$BD_OUT\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HM_BD", stub)
	t.Setenv("BD_OUT", out)
	p := filepath.Join(dir, "g.jsonl")
	if err := os.WriteFile(p, []byte(`{"query":"dolt hang","expected":["gt:gt-1"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body string }{
		{"bare", `[{"id":"gt-1"}]`},
		{"enveloped", `{"schema_version":1,"data":[{"id":"gt-1"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(out, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			var stdout, errb bytes.Buffer
			if code := Run([]string{"eval", "--baseline", "bd", "--golden", p}, &stdout, &errb); code != 0 ||
				!strings.Contains(stdout.String(), "recall=1.00") {
				t.Fatalf("exit %d\n%s%s", code, stdout.String(), errb.String())
			}
		})
	}
	for _, tc := range []struct{ name, body string }{
		{"only a data key", `{"data":[{"id":"gt-1"}]}`},
		{"a pagination block", `{"schema_version":1,"data":[{"id":"gt-1"}],"pagination":{"total":1,"limit":1,"offset":0,"has_more":false}}`},
		{"data null", `{"schema_version":1,"data":null}`},
		{"data an object", `{"schema_version":1,"data":{"id":"gt-1"}}`},
	} {
		t.Run("broken: "+tc.name, func(t *testing.T) {
			if err := os.WriteFile(out, []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			var stdout, errb bytes.Buffer
			if code := Run([]string{"eval", "--baseline", "bd", "--golden", p}, &stdout, &errb); code != 2 {
				t.Fatalf("%s is not a bd result: exit %d", tc.name, code)
			}
		})
	}
}

// Every interactive call leaves one query_log row naming its caller, so hm
// status can say who is asking.
func TestInteractiveCallsWriteQueryLog(t *testing.T) {
	seeded(t)
	t.Setenv("HM_CALLER", "polecat")
	var hits []model.Hit
	if code, stderr := runJSON(t, &hits, "query", "dolt", "hang"); code != 0 {
		t.Fatalf("query: exit %d %s", code, stderr)
	}
	if code, stderr := runJSON(t, &hits, "related", "gt-1"); code != 0 {
		t.Fatalf("related: exit %d %s", code, stderr)
	}
	if code, _, stderr := runContext(t, ctxPatch, "--diff", "-", "--bead", "gt-1"); code != 0 {
		t.Fatalf("context: exit %d %s", code, stderr)
	}
	// --caller overrides $HM_CALLER, so one caller can ask on another's behalf.
	if code, stderr := runJSON(t, &hits, "query", "--caller", "om", "dolt", "hang"); code != 0 {
		t.Fatalf("--caller: exit %d %s", code, stderr)
	}
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), cfg.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.QueryStats(context.Background(), time.Now().Add(-time.Minute))
	if err != nil || st.N != 4 || st.ByCaller["polecat"] != 3 || st.ByCaller["om"] != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	var cmds []string
	rows, err := s.Pool().Query(context.Background(), `select command from query_log order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	if strings.Join(cmds, ",") != "query,related,context,query" {
		t.Fatalf("commands %v", cmds)
	}
}

// A long query is cut at a rune boundary: a byte cut can leave invalid
// UTF-8, which Postgres rejects, losing the row.
func TestCapUTF8KeepsValidUTF8(t *testing.T) {
	s := strings.Repeat("é", 400) // 2 bytes each, so byte 500 lands mid-rune
	got := capUTF8(s, 500)
	if len(got) > 500 || !utf8.ValidString(got) {
		t.Fatalf("cut to %d bytes, valid=%v", len(got), utf8.ValidString(got))
	}
	if short := capUTF8("abc", 500); short != "abc" {
		t.Fatalf("under the cap: %q", short)
	}
}

func TestQueryCLIMaxCharsMustBePositive(t *testing.T) {
	seeded(t)
	var out, errb bytes.Buffer
	if code := Run([]string{"query", "--max-chars", "0", "dolt"}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "--max-chars") {
		t.Fatalf("exit %d %s", code, errb.String())
	}
}

func TestQueryCLIMaxCharsCapsTheBody(t *testing.T) {
	seeded(t)
	var hits []model.Hit
	if code, stderr := runJSON(t, &hits, "query", "--max-chars", "5", "dolt", "hang"); code != 0 || len(hits) == 0 {
		t.Fatalf("exit %d %s", code, stderr)
	}
	for _, h := range hits {
		if len(h.Body) > 5 {
			t.Fatalf("%s body %d bytes over --max-chars 5", h.ID, len(h.Body))
		}
	}
}

// gateSlots rewrites the test town's config so its GPU gate has n slots.
func gateSlots(t *testing.T, n int) {
	t.Helper()
	path := os.Getenv("HM_CONFIG")
	b, _ := os.ReadFile(path)
	cfg := map[string]any{}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["gate"] = map[string]any{"slots": n}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestQueryCLIDeadlineAndReranked(t *testing.T) {
	seeded(t)
	var hits []map[string]any
	if code, stderr := runJSON(t, &hits, "query", "--deadline", "5s", "dolt", "hang"); code != 0 || len(hits) == 0 {
		t.Fatalf("exit %d %s", code, stderr)
	}
	for _, field := range []string{"reranked", "synthetic"} {
		if _, ok := hits[0][field]; !ok {
			t.Fatalf("hit has no %s field: %v", field, hits[0])
		}
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"query", "--deadline", "0s", "dolt"}, &out, &errb); code != 2 {
		t.Fatalf("--deadline 0 exit %d", code)
	}
}

// A free gate slot under a deadline is the full path: the hits are reranked.
func TestQueryCLIGateFullPathReranks(t *testing.T) {
	seeded(t)
	gateSlots(t, 2)
	var hits []model.Hit
	if code, stderr := runJSON(t, &hits, "query", "dolt", "hang"); code != 0 || len(hits) == 0 || !hits[0].Reranked {
		t.Fatalf("exit %d %+v %s", code, hits, stderr)
	}
}

// HoldSlot keeps GPU gate slot 0 in this process for the test's duration:
// acquire from the same database the CLI talks to, on a connection the CLI
// cannot reuse, so a gate.slots 1 town has no free slot.
func holdSlot(t *testing.T, dsn string) {
	t.Helper()
	s, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	conn, err := s.Pool().Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	if _, err := conn.Exec(context.Background(), `select pg_advisory_lock($1)`, gate.Key(0)); err != nil {
		t.Fatal(err)
	}
}

// Every gate slot held and a deadline too short to wait for one: the answer
// degrades — exit 0, hits reranked:false and synthetic:false, and the text
// marker. This is the one path where a first hit is neither synthetic nor
// reranked, so it is what the marker must key on.
func TestQueryCLIDegradedMarkerOnBusyGate(t *testing.T) {
	seeded(t)
	gateSlots(t, 1)
	cfg := map[string]any{}
	b, _ := os.ReadFile(os.Getenv("HM_CONFIG"))
	json.Unmarshal(b, &cfg)
	holdSlot(t, cfg["database_url"].(string))
	var hits []model.Hit
	code, stderr := runJSON(t, &hits, "query", "--deadline", "1500ms", "dolt", "hang")
	if code != 0 || len(hits) == 0 {
		t.Fatalf("exit %d %+v %s", code, hits, stderr)
	}
	for _, h := range hits {
		if h.Reranked || h.Synthetic {
			t.Fatalf("a degraded hit is neither reranked nor synthetic: %+v", h)
		}
	}
	var out, errb bytes.Buffer
	if code := Run([]string{"query", "--deadline", "1500ms", "dolt", "hang"}, &out, &errb); code != 0 || !strings.Contains(out.String(), degradedMarker) {
		t.Fatalf("text: exit %d out %q", code, out.String())
	}
}

// slowEmbedder waits out the call's deadline: the only way to reach the busy
// path from the CLI, where every provider in the registry is fast.
type slowEmbedder struct{}

func (slowEmbedder) Model() string { return testdb.SeedModel }
func (slowEmbedder) Dim() int      { return testdb.SeedDim }

func (slowEmbedder) Embed(ctx context.Context, _ []string) ([][]float32, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// slowEmbedTown rewrites the test town's config to embed with slowEmbedder,
// so any call to it hits the busy path whatever its deadline.
func slowEmbedTown(t *testing.T) {
	t.Helper()
	provider.RegisterEmbedder("slowtest", func(config.Provider) (provider.Embedder, error) {
		return slowEmbedder{}, nil
	})
	cfgPath := os.Getenv("HM_CONFIG")
	cfg := map[string]any{}
	b, _ := os.ReadFile(cfgPath)
	json.Unmarshal(b, &cfg)
	cfg["embed"] = map[string]any{"provider": "slowtest", "model": testdb.SeedModel, "dim": testdb.SeedDim}
	b, _ = json.Marshal(cfg)
	if err := os.WriteFile(filepath.Clean(cfgPath), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A deadline that runs out during the embed is exit 3: there was no vector,
// so there is no answer worth returning.
func TestQueryCLIBusyIsExit3(t *testing.T) {
	seeded(t)
	slowEmbedTown(t)
	var out, errb bytes.Buffer
	if code := Run([]string{"query", "--deadline", "50ms", "dolt"}, &out, &errb); code != 3 {
		t.Fatalf("exit %d, want 3; stderr %q", code, errb.String())
	}
}

// A root-style rig (<rig>/.beads with metadata.json, no redirect) keeps its
// store at the rig root, so --baseline bd runs its search and its list --brief
// there, not in mayor/rig.
func TestEvalCLIBaselineBDUsesRigRootForARootStyleRig(t *testing.T) {
	townRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(townRoot, "rigs.json"), []byte(`{"rigs":{"gt":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	rigRoot := filepath.Join(townRoot, "gt")
	if err := os.MkdirAll(filepath.Join(rigRoot, "mayor", "rig"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rigRoot, ".beads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rigRoot, ".beads", "metadata.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := json.Marshal(map[string]any{"town_root": townRoot, "extra_repos": []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(townRoot, "config.json"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HM_CONFIG", filepath.Join(townRoot, "config.json"))
	dir := t.TempDir()
	log := filepath.Join(dir, "argv.log")
	stub := filepath.Join(dir, "bd")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho \"$@\" >> "+log+"\necho '[{\"id\":\"gt-1\"}]'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HM_BD", stub)
	p := filepath.Join(dir, "g.jsonl")
	if err := os.WriteFile(p, []byte(`{"query":"dolt hang","expected":["gt:gt-1"]}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, errb bytes.Buffer
	if code := Run([]string{"eval", "--baseline", "bd", "--golden", p}, &stdout, &errb); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, stdout.String(), errb.String())
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-C " + rigRoot + " search dolt --json", "-C " + rigRoot + " list --brief --status"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("argv lacks %q:\n%s", want, b)
		}
	}
	if strings.Contains(string(b), "mayor/rig") {
		t.Fatalf("bd ran in mayor/rig:\n%s", b)
	}
}

// TestQueryRelatedContextCLIDocRigs: every CLI query path sets DocRigs to the configured roots.
func TestQueryRelatedContextCLIDocRigs(t *testing.T) {
	seeded(t)
	dsn := map[string]any{}
	b, _ := os.ReadFile(os.Getenv("HM_CONFIG"))
	json.Unmarshal(b, &dsn)
	s, err := store.Open(context.Background(), dsn["database_url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, rig := range []string{"gt", "gone"} {
		doc := model.Document{Kind: model.KindDoc, Rig: rig, SourceID: rig + "-doc", Title: "Dolt push hang", Body: "dolt push hang " + rig, ContentHash: rig, Provenance: model.Provenance{Rig: rig, ID: rig + "-doc", Path: rig + "/d.md"}}
		if _, _, err := s.UpsertDocument(context.Background(), doc, []model.Chunk{{Ordinal: 0, Text: "dolt push hang " + rig}}); err != nil {
			t.Fatal(err)
		}
	}
	// hitIDs runs one command with --json and decodes its stdout into hits.
	hitIDs := func(args ...string) map[string]bool {
		t.Helper()
		var out, errb bytes.Buffer
		if code := Run(append(args, "--json"), &out, &errb); code != 0 {
			t.Fatalf("%v: exit %d\n%s%s", args, code, out.String(), errb.String())
		}
		var hits []model.Hit
		if err := json.Unmarshal(out.Bytes(), &hits); err != nil {
			t.Fatalf("%v: decode: %v\n%s", args, err, out.String())
		}
		ids := map[string]bool{}
		for _, h := range hits {
			ids[h.ID] = true
		}
		return ids
	}
	for _, tc := range []struct {
		args       []string
		has, lacks string
	}{
		{[]string{"query", "dolt push hang"}, "gt-doc", "gone-doc"},
		{[]string{"related", "gt-1"}, "gt-doc", "gone-doc"},
		{[]string{"query", "--rig", "gone", "dolt push hang"}, "gone-doc", "gt-doc"},
	} {
		if ids := hitIDs(tc.args...); !ids[tc.has] || ids[tc.lacks] {
			t.Fatalf("%v: hits %v; want %s present and %s absent", tc.args, ids, tc.has, tc.lacks)
		}
	}
	code, res, stderr := runContext(t, ctxPatch, "--diff", "-", "--bead", "gt-1", "--limit", "10")
	ids := map[string]bool{}
	for _, h := range res.Hits {
		ids[h.ID] = true
	}
	if code != 0 || !ids["gt-doc"] || ids["gone-doc"] {
		t.Fatalf("context: exit %d hits %v %s", code, ids, stderr)
	}
}
