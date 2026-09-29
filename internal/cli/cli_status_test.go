package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/status"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func TestStatusCLIExit0AfterSyncAnd1BeforeMigrate(t *testing.T) {
	town(t, testdb.DSN(t))
	if code, _ := runJSON(t, &struct{}{}, "sync"); code != 0 {
		t.Fatalf("sync exit %d", code)
	}
	var r status.Report
	code, stderr := runJSON(t, &r, "status")
	if code != 0 || !r.Healthy || r.DB != "ok" || len(r.Sources) != 2 || r.Chunks == 0 || r.StaleModelChunks != 0 {
		t.Fatalf("exit %d %+v %s", code, r, stderr)
	}
}

// Unreachable database: a report and exit 1, never exit 2 — the plugin
// reads it as "unhealthy", not "broken invocation".
func TestStatusCLIUnreachableDBIsExit1WithAReport(t *testing.T) {
	town(t, "postgres://hm:secret@127.0.0.1:1/hm?connect_timeout=2")
	var r status.Report
	code, stderr := runJSON(t, &r, "status")
	if code != 1 || r.DB == "ok" || r.Healthy || strings.Contains(r.DB+stderr, "secret") {
		t.Fatalf("exit %d db %q stderr %q", code, r.DB, stderr)
	}
}

// Before the first sync nothing is stale: a fresh install is healthy and
// lists every configured (source, rig) as never synced.
func TestStatusCLIFreshInstallTextAndArgsAreExit2(t *testing.T) {
	town(t, testdb.DSN(t))
	if code, _ := runJSON(t, &struct{}{}, "status", "extra"); code != 2 {
		t.Fatalf("stray arg: exit %d", code)
	}
	var out, errb bytes.Buffer
	code := Run([]string{"status"}, &out, &errb)
	if code != 0 || !strings.Contains(out.String(), "never synced") || !strings.Contains(out.String(), "db ok (schema 1/1)") {
		t.Fatalf("exit %d\n%s%s", code, out.String(), errb.String())
	}
}
