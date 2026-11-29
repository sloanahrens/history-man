package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/status"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

func TestStatusCLIExit0AfterSync(t *testing.T) {
	town(t, testdb.DSN(t))
	if code, _ := runJSON(t, &struct{}{}, "sync"); code != 0 {
		t.Fatalf("sync exit %d", code)
	}
	var r status.Report
	code, stderr := runJSON(t, &r, "status")
	if code != 0 || !r.Healthy || r.DB != status.DBOK || len(r.Sources) != 4 || r.Chunks == 0 || r.StaleModelChunks != 0 {
		t.Fatalf("exit %d %+v %s", code, r, stderr)
	}
}

// Unreachable database: a report and exit 1, never exit 2 — the plugin
// reads it as "unhealthy", not "broken invocation".
func TestStatusCLIUnreachableDBIsExit1WithAReport(t *testing.T) {
	town(t, "postgres://hm:secret@127.0.0.1:1/hm?connect_timeout=2")
	var r status.Report
	code, stderr := runJSON(t, &r, "status")
	if code != 1 || r.DB != status.DBUnreachable || r.DBError == "" || r.Healthy || strings.Contains(r.DBError+stderr, "secret") {
		t.Fatalf("exit %d db %q stderr %q", code, r.DB, stderr)
	}
}

// The input the command hands status names every source and only the git readers.
func TestStatusInputGitSources(t *testing.T) {
	cfg := config.Default()
	cfg.TownRoot = t.TempDir()
	in := statusInput(cfg, []config.Root{{Name: "gt", IsRig: true}}, "stub", nil)
	if got := strings.Join(in.Sources, ",") + " git:" + strings.Join(in.GitSources, ","); got != "beads,docs,commits,verdicts git:commits,verdicts" {
		t.Fatalf("sources %q; want every source and exactly the git readers", got)
	}
}

func TestStatusCLIStrayArgIsExit2(t *testing.T) {
	town(t, testdb.DSN(t))
	if code, _ := runJSON(t, &struct{}{}, "status", "extra"); code != 2 {
		t.Fatalf("stray arg: exit %d", code)
	}
}

// Before the first sync nothing has been tried: a fresh install is healthy
// and lists every configured (source, rig) as never synced.
func TestStatusCLIFreshInstallIsExit0InText(t *testing.T) {
	town(t, testdb.DSN(t))
	var out, errb bytes.Buffer
	code := Run([]string{"status"}, &out, &errb)
	if code != 0 || !strings.Contains(out.String(), "never synced") || !strings.Contains(out.String(), "db ok (schema ") {
		t.Fatalf("exit %d\n%s%s", code, out.String(), errb.String())
	}
}

// A rig whose bd fails is exit 1 from the first failed sync on, with the
// failure in the report.
func TestStatusCLIFailingSyncIsExit1(t *testing.T) {
	bdDir, _ := town(t, testdb.DSN(t))
	os.WriteFile(filepath.Join(bdDir, "list.json"), []byte("not json"), 0o644)
	runJSON(t, &struct{}{}, "sync") // exit 2: bd fails on every rig
	var r status.Report
	code, _ := runJSON(t, &r, "status")
	if code != 1 || r.Healthy || !r.Sources[0].Failing {
		t.Fatalf("exit %d %+v", code, r.Sources)
	}
}

func TestStatusCLIUnmigratedIsExit1(t *testing.T) {
	town(t, testdb.EmptyDSN(t))
	var r status.Report
	if code, _ := runJSON(t, &r, "status"); code != 1 || r.DB != status.DBUnmigrated {
		t.Fatalf("exit %d db %q", code, r.DB)
	}
}
