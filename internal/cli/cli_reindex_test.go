package cli

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func runJSON(t *testing.T, v any, args ...string) (int, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := Run(append(append([]string(nil), args...), "--json"), &out, &errb)
	if out.Len() > 0 {
		if err := json.Unmarshal(out.Bytes(), v); err != nil {
			t.Fatalf("%v: stdout is not JSON: %v\n%s", args, err, out.String())
		}
	}
	return code, errb.String()
}

func TestReindexEmbedsThenBuildsTheIndexOnce(t *testing.T) {
	town(t, testdb.DSN(t))
	var empty reindexReport
	if code, stderr := runJSON(t, &empty, "reindex"); code != 0 || empty.IndexPresent || empty.Dim != 0 {
		t.Fatalf("empty db: exit %d %+v %s", code, empty, stderr)
	}
	// sync embeds; reindex then finds the stored dimension and builds.
	if code, _ := runJSON(t, &struct{}{}, "sync"); code != 0 {
		t.Fatalf("sync exit %d", code)
	}
	var r reindexReport
	if code, stderr := runJSON(t, &r, "reindex"); code != 0 || !r.IndexCreated || !r.IndexPresent || r.Dim != 8 || r.Model != "stub" || r.StaleChunks != 0 {
		t.Fatalf("exit %d %+v %s", code, r, stderr)
	}
	var again reindexReport
	if code, _ := runJSON(t, &again, "reindex"); code != 0 || again.IndexCreated || !again.IndexPresent || again.Embedded != 0 {
		t.Fatalf("second reindex must be a no-op: exit %d %+v", code, again)
	}
}

func TestReindexExit2OnArgsAndUnreachableDB(t *testing.T) {
	town(t, "postgres://hm:hm@127.0.0.1:1/hm?connect_timeout=2")
	if code, _ := runJSON(t, &struct{}{}, "reindex", "extra"); code != 2 {
		t.Fatalf("stray arg: exit %d", code)
	}
	if code, _ := runJSON(t, &struct{}{}, "reindex"); code != 2 {
		t.Fatalf("unreachable db: exit %d", code)
	}
}
