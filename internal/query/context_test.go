package query

import (
	"context"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/provider/stub"
	"github.com/sloanahrens/history-man/internal/store/testdb"
	hmsync "github.com/sloanahrens/history-man/internal/sync"
)

const modifyPatch = `diff --git a/internal/dolt/server.go b/internal/dolt/server.go
index 1111111..2222222 100644
--- a/internal/dolt/server.go
+++ b/internal/dolt/server.go
@@ -10,6 +10,7 @@ func StartServer(cfg Config) error {
 	lock := cfg.LockPath
+	retry(lock)
 	return nil
 }
`

func TestParsePatch(t *testing.T) {
	for name, tc := range map[string]struct {
		patch                    string
		paths, symbols, subjects []string
	}{
		"modify": {modifyPatch, []string{"internal/dolt/server.go"}, []string{"StartServer"}, nil},
		"add": {"diff --git a/new.go b/new.go\nnew file mode 100644\n--- /dev/null\n+++ b/new.go\n@@ -0,0 +1 @@\n+package x\n",
			[]string{"new.go"}, nil, nil},
		"delete": {"diff --git a/old.go b/old.go\ndeleted file mode 100644\n--- a/old.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-package x\n",
			[]string{"old.go"}, nil, nil},
		"rename": {"diff --git a/a/x.go b/b/y.go\nsimilarity index 100%\nrename from a/x.go\nrename to b/y.go\n",
			[]string{"a/x.go", "b/y.go"}, nil, nil},
		"binary": {"diff --git a/img.png b/img.png\nindex 1..2 100644\nBinary files a/img.png and b/img.png differ\n",
			[]string{"img.png"}, nil, nil},
		"mbox": {"From 1234 Mon Sep 17 00:00:00 2001\nFrom: T <t@example.com>\nSubject: [PATCH 1/2] dolt: retry the lock (gt-1)\n\n---\n" + modifyPatch,
			[]string{"internal/dolt/server.go"}, []string{"StartServer"}, []string{"dolt: retry the lock (gt-1)"}},
		"removed lines do not add paths": {"diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1 @@\n---- b/fake.go\n+x\n",
			[]string{"a.go"}, nil, nil},
	} {
		p := parsePatch([]byte(tc.patch))
		if !reflect.DeepEqual(p.paths, tc.paths) || !reflect.DeepEqual(p.symbols, tc.symbols) || !reflect.DeepEqual(p.subjects, tc.subjects) {
			t.Fatalf("%s: got %+v", name, p)
		}
	}
}

func TestBeadCandidatesFromBranchAndText(t *testing.T) {
	got := beadCandidates([]string{"polecat/rust/gt-abc+x1y2", "crew/operator"}, []string{"fix read-only mode (hm-1g5.5)", "gt-abc again"})
	want := []string{"gt-abc", "read-only", "hm-1g5.5"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v (existence in the store filters words like read-only later)", got, want)
	}
}

// contextDeps seeds three beads plus verdicts and commits on dolt/server.go.
func contextDeps(t *testing.T) Deps {
	t.Helper()
	s := testdb.New(t)
	testdb.Seed(t, s)
	ctx := context.Background()
	samePatch := patchIDOf(t, modifyPatch)
	put := func(kind model.Kind, id, title, text string, meta model.Metadata) {
		t.Helper()
		d := model.Document{Kind: kind, Rig: "gt", SourceID: id, Title: title, Body: title + "\n\n" + text, ContentHash: id,
			Metadata: meta, Provenance: model.Provenance{Rig: "gt"}}
		if _, _, err := s.UpsertDocument(ctx, d, []model.Chunk{{Ordinal: 0, Text: text}}); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{"internal/dolt/server.go"}
	put(model.KindVerdict, "mr1:same", "om request_changes 0.4", "[major] internal/dolt/server.go:12 — lock retry loops forever",
		model.Metadata{Paths: paths, PatchID: samePatch})
	put(model.KindVerdict, "mr1:earlier", "om request_changes 0.5", "[major] internal/dolt/server.go:10 — lock never released on error",
		model.Metadata{Paths: paths, PatchID: "earlier-patch"})
	put(model.KindVerdict, "mr2:other", "om approve 0.9", "[minor] internal/witness/patrol.go:3 — lock comment typo",
		model.Metadata{Paths: []string{"internal/witness/patrol.go"}, PatchID: "other-patch"})
	for i, c := range []string{"c1", "c2", "c3", "c4"} {
		put(model.KindCommit, c, "dolt: server lock change "+c, "dolt server lock StartServer "+strings.Repeat("x ", i),
			model.Metadata{Paths: paths})
	}
	e := testdb.SeedEmbedder()
	rows, err := s.ChunksMissingEmbedding(ctx, testdb.SeedModel, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		v, _ := e.Embed(ctx, []string{hmsync.EmbedText(r.Title, r.Text)})
		if err := s.PutEmbeddings(ctx, testdb.SeedModel, testdb.SeedDim, []int64{r.ID}, v); err != nil {
			t.Fatal(err)
		}
	}
	return Deps{Store: s, Embedder: e, Reranker: stub.Reranker{}, MinScore: 0}
}

func patchIDOf(t *testing.T, patch string) string {
	t.Helper()
	cmd := exec.Command("git", "patch-id", "--stable")
	cmd.Stdin = strings.NewReader(patch)
	out, err := cmd.Output()
	if err != nil || len(strings.Fields(string(out))) == 0 {
		t.Fatalf("git patch-id: %v %q", err, out)
	}
	return strings.Fields(string(out))[0]
}

func byID(hits []model.Hit) map[string]model.Hit {
	out := map[string]model.Hit{}
	for _, h := range hits {
		out[h.ID] = h
	}
	return out
}

func TestContextPinsTheBeadAndFindsPathHistory(t *testing.T) {
	d := contextDeps(t)
	res, err := Context(context.Background(), d, ContextInput{Patch: []byte(modifyPatch), Branch: "polecat/rust/gt-1+abcd"}, 6)
	if err != nil {
		t.Fatal(err)
	}
	q := res.Query
	if q.PatchID != patchIDOf(t, modifyPatch) || !reflect.DeepEqual(q.Paths, []string{"internal/dolt/server.go"}) ||
		!reflect.DeepEqual(q.Beads, []string{"gt-1"}) || !strings.Contains(q.Text, "Dolt push hang") {
		t.Fatalf("query %+v", q)
	}
	if len(res.Hits) == 0 || res.Hits[0].ID != "gt-1" || res.Hits[0].Via != ViaRef || res.Hits[0].Rank != 1 {
		t.Fatalf("the referenced bead must be pinned first: %+v", res.Hits)
	}
	// A pinned ref was never a rerank candidate: Synthetic, not degraded.
	if !res.Hits[0].Synthetic || res.Hits[0].Reranked {
		t.Fatalf("a pinned ref hit is synthetic and unreranked: %+v", res.Hits[0])
	}
	got := byID(res.Hits)
	if _, ok := got["mr1:same"]; ok {
		t.Fatal("a verdict on this same patch must be excluded")
	}
	if h, ok := got["mr1:earlier"]; !ok || h.Via != ViaPath {
		t.Fatalf("an earlier verdict on the touched path must be found via path: %+v", res.Hits)
	} else if h.Synthetic {
		t.Fatalf("a search hit is not synthetic: %+v", h)
	}
	if h, ok := got["mr2:other"]; ok && h.Via == ViaPath {
		t.Fatal("a verdict on another path is not a path hit")
	}
	kinds := map[model.Kind]int{}
	for i, h := range res.Hits {
		kinds[h.Kind]++
		if h.Rank != i+1 {
			t.Fatalf("ranks: %+v", res.Hits)
		}
	}
	if kinds[model.KindCommit] > MaxPerKind || len(res.Hits) > 6 {
		t.Fatalf("at most %d per kind, 6 in all: %v", MaxPerKind, kinds)
	}
}

func TestContextBodiesAreCappedAtMaxChars(t *testing.T) {
	d := contextDeps(t)
	res, err := Context(context.Background(), d, ContextInput{Patch: []byte(modifyPatch), Beads: []string{"gt-1"}, MaxChars: 10}, 6)
	if err != nil || len(res.Hits) == 0 {
		t.Fatalf("%+v %v", res, err)
	}
	for _, h := range res.Hits {
		if len(h.Body) > 10+len("…") {
			t.Fatalf("body %q over the cap", h.Body)
		}
	}
}

func TestContextUnknownBeadIDsAreIgnored(t *testing.T) {
	d := contextDeps(t)
	res, err := Context(context.Background(), d, ContextInput{Patch: []byte(modifyPatch), Messages: []string{"fix read-only mode (gt-nope)"}}, 6)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Query.Beads) != 0 {
		t.Fatalf("ids the store does not hold are dropped: %v", res.Query.Beads)
	}
	for _, h := range res.Hits {
		if h.Via == ViaRef {
			t.Fatalf("no ref without a known bead: %+v", h)
		}
	}
}

func TestContextEmptyPatchIsAnErrorAndNoTermsIsEmpty(t *testing.T) {
	d := contextDeps(t)
	if _, err := Context(context.Background(), d, ContextInput{Patch: []byte("  \n")}, 6); err == nil {
		t.Fatal("an empty patch is an error")
	}
	res, err := Context(context.Background(), d, ContextInput{Patch: []byte("not a diff at all\n")}, 6)
	if err != nil || res.Hits == nil || len(res.Hits) != 0 {
		t.Fatalf("a patch with no usable terms is an empty result: %+v %v", res, err)
	}
}

// A verdict that names the bead the change implements is found via bead
// even when it touches none of the change's paths. (A verdict, not a commit:
// the path-matched commits already fill the per-kind cap.)
func TestContextFindsHistoryThatMentionsTheBead(t *testing.T) {
	d := contextDeps(t)
	ctx := context.Background()
	doc := model.Document{Kind: model.KindVerdict, Rig: "gt", SourceID: "cb", Title: "witness: retry push after hang",
		Body: "witness: retry push after hang", ContentHash: "cb",
		Metadata: model.Metadata{Paths: []string{"internal/witness/x.go"}, Beads: []string{"gt-1"}}}
	if _, _, err := d.Store.UpsertDocument(ctx, doc, []model.Chunk{{Ordinal: 0, Text: doc.Body}}); err != nil {
		t.Fatal(err)
	}
	embedPending(t, d)
	res, err := Context(ctx, d, ContextInput{Patch: []byte(modifyPatch), Beads: []string{"gt-1"}}, 8)
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := byID(res.Hits)["cb"]; !ok || h.Via != ViaBead {
		var got []string
		for _, h := range res.Hits {
			got = append(got, h.ID+"/"+h.Via)
		}
		t.Fatalf("want cb via bead; got %v, query %+v", got, res.Query)
	}
}

// A document both searches find keeps the more specific label, whichever
// search scored it higher.
func TestContextPathLabelWinsOverSemantic(t *testing.T) {
	d := contextDeps(t)
	res, err := Context(context.Background(), d, ContextInput{Patch: []byte(modifyPatch)}, 8)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range res.Hits {
		if strings.HasPrefix(h.ID, "c") && h.Via != ViaPath {
			t.Fatalf("commit %s touches the path but is labelled %q", h.ID, h.Via)
		}
	}
}

func TestContextProviderFailureIsAnError(t *testing.T) {
	d := contextDeps(t)
	d.Embedder = failingEmbedder{testdb.SeedEmbedder()}
	if _, err := Context(context.Background(), d, ContextInput{Patch: []byte(modifyPatch)}, 6); err == nil {
		t.Fatal("an embedder failure must be an error")
	}
	d = contextDeps(t)
	d.Reranker = failingReranker{scores: -1}
	if _, err := Context(context.Background(), d, ContextInput{Patch: []byte(modifyPatch)}, 6); err == nil {
		t.Fatal("a reranker failure must be an error")
	}
}

func TestPatchIDOfANonDiffIsEmptyNotAnError(t *testing.T) {
	for _, in := range []string{"not a diff at all\n", "just\nsome\nprose\n"} {
		if id, err := patchID(context.Background(), []byte(in)); err != nil || id != "" {
			t.Fatalf("%q: id %q err %v", in, id, err)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := patchID(context.Background(), []byte(modifyPatch)); err == nil {
		t.Fatal("no git at all is an error")
	}
}

func embedPending(t *testing.T, d Deps) {
	t.Helper()
	ctx := context.Background()
	rows, err := d.Store.ChunksMissingEmbedding(ctx, testdb.SeedModel, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		v, _ := d.Embedder.Embed(ctx, []string{hmsync.EmbedText(r.Title, r.Text)})
		if err := d.Store.PutEmbeddings(ctx, testdb.SeedModel, testdb.SeedDim, []int64{r.ID}, v); err != nil {
			t.Fatal(err)
		}
	}
}

// A landed change's own commits are in the store; they are never returned
// as its history.
func TestContextExcludesTheChangesOwnCommits(t *testing.T) {
	d := contextDeps(t)
	res, err := Context(context.Background(), d, ContextInput{Patch: []byte(modifyPatch), Commits: []string{"c1", "c2"}}, 8)
	if err != nil {
		t.Fatal(err)
	}
	got := byID(res.Hits)
	if _, ok := got["c1"]; ok {
		t.Fatalf("own commit c1 returned: %+v", res.Hits)
	}
	if _, ok := got["c2"]; ok {
		t.Fatalf("own commit c2 returned: %+v", res.Hits)
	}
	if _, ok := got["c3"]; !ok {
		t.Fatalf("other commits still count: %+v", res.Hits)
	}
}

// A message naming the MR it answers pins that MR's earlier verdicts (via
// mr), except a verdict on this same patch.
func TestContextPinsVerdictsOfANamedMR(t *testing.T) {
	d := contextDeps(t)
	ctx := context.Background()
	for _, v := range []struct{ id, pid string }{{"gt-wisp-sch5:earlier", "p-earlier"}, {"gt-wisp-sch5:same", patchIDOf(t, modifyPatch)}} {
		doc := model.Document{Kind: model.KindVerdict, Rig: "gt", SourceID: v.id, Title: "om request_changes 0.4: unrelated words",
			Body: "unrelated words", ContentHash: v.id, Metadata: model.Metadata{PatchID: v.pid}, Provenance: model.Provenance{Rig: "gt", MR: "gt-wisp-sch5"}}
		if _, _, err := d.Store.UpsertDocument(ctx, doc, []model.Chunk{{Ordinal: 0, Text: doc.Body}}); err != nil {
			t.Fatal(err)
		}
	}
	embedPending(t, d)
	res, err := Context(ctx, d, ContextInput{Patch: []byte(modifyPatch), Messages: []string{"fix review findings\n\nAddresses gt-wisp-sch5."}}, 6)
	if err != nil {
		t.Fatal(err)
	}
	got := byID(res.Hits)
	if h, ok := got["gt-wisp-sch5:earlier"]; !ok || h.Via != ViaMR {
		t.Fatalf("want the MR's earlier verdict via mr: %+v", res.Hits)
	}
	if _, ok := got["gt-wisp-sch5:same"]; ok {
		t.Fatal("a verdict on this same patch is never pinned")
	}
	if len(res.Query.MRs) != 1 || res.Query.MRs[0] != "gt-wisp-sch5" {
		t.Fatalf("query %+v", res.Query)
	}
}

// Pins are the newest verdicts across every named MR, not the first MR's;
// a pinned hit keeps its typed provenance.
func TestContextMRPinsAreNewestAcrossMRs(t *testing.T) {
	d := contextDeps(t)
	ctx := context.Background()
	for _, v := range []struct{ id, mr, at string }{
		{"gt-wisp-old1:a", "gt-wisp-old1", "2026-09-01T00:00:00Z"},
		{"gt-wisp-old1:b", "gt-wisp-old1", "2026-09-02T00:00:00Z"},
		{"gt-wisp-new2:c", "gt-wisp-new2", "2026-09-20T00:00:00Z"},
	} {
		doc := model.Document{Kind: model.KindVerdict, Rig: "gt", SourceID: v.id, Title: "om request_changes 0.4: x", Body: "x",
			ContentHash: v.id, Metadata: model.Metadata{UpdatedAt: v.at}, Provenance: model.Provenance{Rig: "gt", MR: v.mr, ReviewedSHA: "abc"}}
		if _, _, err := d.Store.UpsertDocument(ctx, doc, []model.Chunk{{Ordinal: 0, Text: "x"}}); err != nil {
			t.Fatal(err)
		}
	}
	embedPending(t, d)
	res, err := Context(ctx, d, ContextInput{Patch: []byte(modifyPatch), Branch: "polecat/x/gt-wisp-old1", Messages: []string{"answers gt-wisp-new2 and gt-wisp-nope"}}, 8)
	if err != nil {
		t.Fatal(err)
	}
	var pinned []string
	for _, h := range res.Hits {
		if h.Via == ViaMR {
			pinned = append(pinned, h.ID)
			if h.Provenance.MR == "" || h.Provenance.ReviewedSHA != "abc" {
				t.Fatalf("pinned hit lost its provenance: %+v", h)
			}
		}
	}
	if !reflect.DeepEqual(pinned, []string{"gt-wisp-new2:c", "gt-wisp-old1:b"}) {
		t.Fatalf("pinned %v", pinned)
	}
	if !reflect.DeepEqual(res.Query.MRs, []string{"gt-wisp-new2", "gt-wisp-old1"}) {
		t.Fatalf("mrs %v (only MRs that got a pin; gt-wisp-nope has no verdict)", res.Query.MRs)
	}
}
