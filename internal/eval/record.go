package eval

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Record is one line of an eval --record file; Dropped marks a run below its baseline.
type Record struct {
	Date           string  `json:"date"`
	Cases          int     `json:"cases"`
	K              int     `json:"k"`
	MeanRecall     float64 `json:"mean_recall"`
	Seconds        float64 `json:"seconds"`
	RerankPrimary  int     `json:"rerank_primary"`
	RerankFallback int     `json:"rerank_fallback"`
	Dropped        bool    `json:"dropped,omitempty"`
}

// Mixed reports whether the fallback reranker answered any call of the run.
func (r Record) Mixed() bool { return r.RerankFallback > 0 }

// JudgeRecord compares meanRecall with the last line in lines that is neither
// dropped nor mixed: below that baseline minus margin means dropped, and no such
// line makes this the first baseline. It returns the baseline and refuses bad JSON.
func JudgeRecord(lines []string, meanRecall, margin float64) (dropped bool, baseline *Record, err error) {
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return false, nil, fmt.Errorf("record line %d: %w", i+1, err)
		}
		if !rec.Dropped && !rec.Mixed() {
			b := rec
			baseline = &b
		}
	}
	if baseline == nil {
		return false, nil, nil
	}
	return meanRecall < baseline.MeanRecall-margin, baseline, nil
}
