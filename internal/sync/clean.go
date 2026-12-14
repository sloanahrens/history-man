package sync

import (
	"reflect"
	"strings"

	"github.com/sloanahrens/history-man/internal/model"
)

// cleanString drops NUL bytes and replaces each run of invalid UTF-8 with
// U+FFFD; a string holding neither comes back as it is.
func cleanString(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "�"), "\x00", "")
}

// cleanDocument cleans the document's text fields — title, body, metadata,
// provenance, units and their provenance — after Fetch and before chunking.
// Body and each unit's text take the same change, so a unit stays a
// substring of its body. A clean document comes back unchanged.
func cleanDocument(doc model.Document) (model.Document, bool) {
	changed := false
	str := func(s string) string {
		out := cleanString(s)
		changed = changed || out != s
		return out
	}
	doc.Title, doc.Body = str(doc.Title), str(doc.Body)
	// Every string field of Metadata and Provenance is cleaned, so a field
	// added later cannot reintroduce a byte the jsonb column refuses.
	cleanStruct := func(v reflect.Value) {
		for i := 0; i < v.NumField(); i++ {
			f := v.Field(i)
			switch {
			case f.Kind() == reflect.String:
				f.SetString(str(f.String()))
			case f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.String:
				for j := 0; j < f.Len(); j++ {
					f.Index(j).SetString(str(f.Index(j).String()))
				}
			}
		}
	}
	cleanStruct(reflect.ValueOf(&doc.Metadata).Elem())
	cleanStruct(reflect.ValueOf(&doc.Provenance).Elem())
	for i := range doc.Units {
		doc.Units[i].Text = str(doc.Units[i].Text)
		cleanStruct(reflect.ValueOf(&doc.Units[i].Provenance).Elem())
	}
	return doc, changed
}
