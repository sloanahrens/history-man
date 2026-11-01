package cli

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/model"
	"github.com/sloanahrens/history-man/internal/store"
)

// queryKinds is every document kind a --kind value may name, in the order the
// help text lists them.
var queryKinds = []string{
	string(model.KindBead), string(model.KindDoc), string(model.KindVerdict), string(model.KindCommit),
}

// validateFilter refuses a filter value that names nothing: a --rig that is
// neither a configured root nor a rig the store holds documents for, and a
// --kind that is not one of the four stored kinds. Both are enumerated, so a
// typo is the caller's mistake and the answer is "no such rig", never "no
// results". Status, label, type and path are free text from bd and the repos,
// and are left alone.
func validateFilter(f model.Filter, knownRigs []string) error {
	if len(f.Rigs) > 0 {
		known := make(map[string]bool, len(knownRigs))
		for _, r := range knownRigs {
			known[r] = true
		}
		for _, r := range f.Rigs {
			if !known[r] {
				valid := strings.Join(knownRigs, ", ")
				if valid == "" {
					valid = "none configured or indexed"
				}
				return fmt.Errorf("--rig %q names no rig; known rigs: %s", r, valid)
			}
		}
	}
	if len(f.Kinds) > 0 {
		known := make(map[string]bool, len(queryKinds))
		for _, k := range queryKinds {
			known[k] = true
		}
		for _, k := range f.Kinds {
			if !known[k] {
				return fmt.Errorf("--kind %q is not a kind; valid kinds: %s", k, strings.Join(queryKinds, ", "))
			}
		}
	}
	return nil
}

// knownRigs is every rig a --rig value may name: the configured roots plus
// every rig the store holds documents for, tombstones included, so a rig that
// is no longer configured still answers by its history. A rig the store only
// ever tried to sync has no history to answer from and is not listed.
func knownRigs(roots []config.Root, stats map[string]*store.SourceStat) []string {
	known := make(map[string]bool, len(roots))
	for _, r := range roots {
		known[r.Name] = true
	}
	for _, st := range stats {
		if st.Documents+st.Tombstones > 0 {
			known[st.Rig] = true
		}
	}
	out := make([]string, 0, len(known))
	for name := range known {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
