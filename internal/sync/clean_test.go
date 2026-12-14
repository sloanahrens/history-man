package sync

import (
	"reflect"
	"testing"

	"github.com/sloanahrens/history-man/internal/model"
)

func TestCleanDocument(t *testing.T) {
	t.Parallel()
	doc := func(s string) model.Document {
		return model.Document{
			Title: s, Body: s,
			Metadata:   model.Metadata{Status: s, Labels: []string{s}},
			Provenance: model.Provenance{Heading: s},
			Units:      []model.Unit{{Text: s, Provenance: model.Provenance{Heading: s}}},
		}
	}
	for _, tc := range []struct{ name, in, want string }{
		{"clean", "a b", "a b"},
		{"nul", "a\x00b", "ab"},
		{"invalid utf-8", "a\xffb", "a�b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, changed := cleanDocument(doc(tc.in))
			if want := doc(tc.want); !reflect.DeepEqual(got, want) || changed != (tc.in != tc.want) {
				t.Fatalf("got %+v changed %v, want %+v", got, changed, want)
			}
		})
	}
}
