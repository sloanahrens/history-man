package cli

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store/testdb"
)

// An om note on the rig's clone is synced, embedded and found by hm query,
// and the hit carries the verdict's typed provenance down to the finding.
func TestSyncAndQueryAVerdictEndToEnd(t *testing.T) {
	_, rigRoot := town(t, testdb.DSN(t))
	head := strings.TrimSpace(gitOut(t, rigRoot, "rev-parse", "HEAD"))
	note := `{"rig":"gt","mr":"gt-wisp-abc","worker":"rust","base_sha":"` + head + `","head_sha":"` + head + `",` +
		`"patch_id":"p1","score":0.4,"verdict":"request_changes","reviewed_at":"2026-09-20T10:00:00Z",` +
		`"findings":[{"id":"f00000000001","severity":"major","path":"internal/shlex/split.go","line":12,` +
		`"title":"shlex fallback fails open on malformed quoting"}]}`
	gitOut(t, rigRoot, "notes", "--ref=om", "add", "-m", note, head)

	if code, got, stderr := runSync(t); code != 0 || report(got, "verdicts").Changed != 1 {
		t.Fatalf("sync exit %d %+v %s", code, got, stderr)
	}
	var hits []model.Hit
	code, stderr := runJSON(t, &hits, "query", "--kind", "verdict", "shlex", "fallback", "malformed", "quoting")
	if code != 0 || len(hits) != 1 {
		t.Fatalf("query exit %d %+v %s", code, hits, stderr)
	}
	h := hits[0]
	p, c := h.Provenance, h.ChildProvenance
	if h.Kind != model.KindVerdict || h.ID != "gt-wisp-abc:"+head || p.Rig != "gt" || p.MR != "gt-wisp-abc" ||
		p.ReviewedSHA != head || c.FindingID != "f00000000001" || !strings.Contains(h.Body, "shlex fallback fails open") {
		t.Fatalf("hit %+v", h)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func report(o syncOut, source string) (r struct{ Changed int }) {
	for _, rr := range o.Rigs {
		if rr.Source == source {
			r.Changed = rr.Changed
		}
	}
	return r
}
