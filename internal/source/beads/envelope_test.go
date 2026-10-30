package beads

import (
	"context"
	"strings"
	"testing"
)

// bare and enveloped are the same answer in the two shapes bd prints: older bd
// printed the payload bare, and the bd of be-bxjn wraps it as {"schema_version"
// : N, "data": <payload>}. Both must reach the reader as the same issues.

const bareList = `[{"id":"gt-1","updated_at":"2026-09-10T10:00:00Z"},` +
	`{"id":"gt-2","updated_at":"2026-09-11T10:00:00Z"}]`

const envelopedList = `{"schema_version":1,"data":[{"id":"gt-1","updated_at":"2026-09-10T10:00:00Z"},` +
	`{"id":"gt-2","updated_at":"2026-09-11T10:00:00Z"}]}`

// A truncated page carries a pagination block beside data. It must be refused,
// never unwrapped: a partial listing read as the whole would tombstone every
// stored id it omits.
const envelopedListPaged = `{"schema_version":1,"data":[{"id":"gt-1","updated_at":"2026-09-10T10:00:00Z"},` +
	`{"id":"gt-2","updated_at":"2026-09-11T10:00:00Z"}],"pagination":{"total":2,"limit":2,"offset":0,"has_more":false}}`

// TestListReadsBareAndEnvelopedResultAlike drives List — the production caller —
// so deleting the unwrap call turns this red on the enveloped rows.
func TestListReadsBareAndEnvelopedResultAlike(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"bare", bareList},
		{"enveloped", envelopedList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, root := fakeAt(t, map[string]string{"list.json": tc.body})
			ls, err := b.List(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			if len(ls) != 2 || ls[0].ID != "gt-1" || ls[1].ID != "gt-2" {
				t.Fatalf("listing %v; want gt-1 and gt-2", ls)
			}
			if ls[1].UpdatedAt.UTC().Format("2006-01-02T15:04:05Z") != "2026-09-11T10:00:00Z" {
				t.Fatalf("gt-2 updated_at %s", ls[1].UpdatedAt)
			}
		})
	}
}

const bareShow = `[{"id":"gt-1","title":"Dolt hang on push","status":"closed","issue_type":"bug",` +
	`"priority":1,"description":"d","updated_at":"2026-09-10T10:00:00Z"}]`

const envelopedShow = `{"schema_version":1,"data":[{"id":"gt-1","title":"Dolt hang on push",` +
	`"status":"closed","issue_type":"bug","priority":1,"description":"d",` +
	`"updated_at":"2026-09-10T10:00:00Z"}]}`

const envelopedShowPaged = `{"schema_version":1,"data":[{"id":"gt-1","title":"Dolt hang on push",` +
	`"status":"closed","issue_type":"bug","priority":1,"description":"d",` +
	`"updated_at":"2026-09-10T10:00:00Z"}],"pagination":{"total":1,"limit":1,"offset":0,"has_more":false}}`

// TestFetchReadsBareAndEnvelopedResultAlike is the same proof for show.
func TestFetchReadsBareAndEnvelopedResultAlike(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"bare", bareShow},
		{"enveloped", envelopedShow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, root := fakeAt(t, map[string]string{"show_gt-1.json": tc.body})
			d, err := b.Fetch(context.Background(), root, "gt-1")
			if err != nil {
				t.Fatal(err)
			}
			if d.SourceID != "gt-1" || d.Title != "Dolt hang on push" || d.Metadata.Status != "closed" {
				t.Fatalf("%+v", d)
			}
			if d.SourceUpdatedAt == nil {
				t.Fatal("SourceUpdatedAt is nil; the reader did not see the payload")
			}
		})
	}
}

// An object is not unwrapped because it happens to carry a key named data, nor
// because it carries schema_version without data. Both are read as they came,
// and since neither is a bead list the caller's decode rejects them — so a
// reader that unwrapped on a weaker rule would silently read a field of the
// wrong object as its payload.
func TestListRejectsObjectThatIsNotAnEnvelope(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"only a data key", `{"data":[{"id":"gt-1","updated_at":"2026-09-10T10:00:00Z"}]}`},
		{"schema_version without data", `{"schema_version":1}`},
		{"an extra top-level key", `{"schema_version":1,"data":[],"warning":"x"}`},
		{"a pagination block", envelopedListPaged},
		{"data null", `{"schema_version":1,"data":null}`},
		{"data an object", `{"schema_version":1,"data":{"id":"gt-1"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, root := fakeAt(t, map[string]string{"list.json": tc.body})
			ls, err := b.List(context.Background(), root)
			if err == nil {
				t.Fatalf("got %v; a non-envelope object must not be read as a listing", ls)
			}
			if !strings.Contains(err.Error(), "bd list json") {
				t.Fatalf("error %v must name the decode", err)
			}
		})
	}
}

func TestFetchRejectsObjectThatIsNotAnEnvelope(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"only a data key", `{"data":[{"id":"gt-1","title":"t","updated_at":"2026-09-10T10:00:00Z"}]}`},
		{"schema_version without data", `{"schema_version":1}`},
		{"an extra top-level key", `{"schema_version":1,"data":[{"id":"gt-1"}],"warning":"x"}`},
		{"a pagination block", envelopedShowPaged},
		{"data null", `{"schema_version":1,"data":null}`},
		{"data an object", `{"schema_version":1,"data":{"id":"gt-1"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, root := fakeAt(t, map[string]string{"show_gt-1.json": tc.body})
			if d, err := b.Fetch(context.Background(), root, "gt-1"); err == nil {
				t.Fatalf("got %+v; a non-envelope object must not be read as a bead", d)
			}
		})
	}
}
