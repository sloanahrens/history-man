// Package model holds the value types every other package shares.
package model

import "time"

type Kind string

const (
	KindBead    Kind = "bead"
	KindDoc     Kind = "doc"
	KindVerdict Kind = "verdict" // M2
	KindCommit  Kind = "commit"  // M2
)

// Provenance is the typed reference from a hit back to its origin. Only the
// fields for the document's Kind are set; the rest stay empty and are omitted.
type Provenance struct {
	Rig         string   `json:"rig,omitempty"`
	ID          string   `json:"id,omitempty"`    // bead id
	Field       string   `json:"field,omitempty"` // description | acceptance | notes:<section> | comment:<n>
	UpdatedAt   string   `json:"updated_at,omitempty"`
	Repo        string   `json:"repo,omitempty"`
	Path        string   `json:"path,omitempty"`
	Heading     string   `json:"heading,omitempty"`
	Commit      string   `json:"commit,omitempty"`
	MR          string   `json:"mr,omitempty"`
	ReviewedSHA string   `json:"reviewed_sha,omitempty"`
	FindingID   string   `json:"finding_id,omitempty"`
	SHA         string   `json:"sha,omitempty"`
	Paths       []string `json:"paths,omitempty"`
}

// Metadata is the prefilter shape stored in documents.metadata.
type Metadata struct {
	Status    string   `json:"status,omitempty"`
	Type      string   `json:"type,omitempty"`
	Priority  *int     `json:"priority,omitempty"`
	Labels    []string `json:"labels,omitempty"`
	Paths     []string `json:"paths,omitempty"`
	Deps      []string `json:"deps,omitempty"`       // bead ids this bead depends on (beads only)
	Beads     []string `json:"beads,omitempty"`      // bead ids a commit or verdict names
	PatchID   string   `json:"patch_id,omitempty"`   // verdicts: the reviewed diff's git patch-id
	UpdatedAt string   `json:"updated_at,omitempty"` // RFC3339
}

// Unit is a natural boundary inside a document before size splitting.
type Unit struct {
	Text       string
	Provenance Provenance // child-level fields only (Field / Heading / FindingID)
}

type Document struct {
	Kind            Kind
	Rig             string
	SourceID        string
	Title           string
	Body            string
	Metadata        Metadata
	Provenance      Provenance
	ContentHash     string
	SourceUpdatedAt *time.Time
	Units           []Unit // input to the chunker; not stored as-is
}

type Chunk struct {
	Ordinal    int
	Text       string
	Provenance Provenance
}

type Filter struct {
	Rigs, Kinds, Statuses, Labels, Paths, Types []string
	DocRigs                                     []string // when non-empty, keeps only docs whose rig is listed
	Priority                                    *int
	Since, Until                                *time.Time
	IncludeDeleted                              bool
	// Beads keeps documents whose metadata mentions any of these bead ids
	// (commits and verdicts); ExcludePatchIDs drops documents carrying one of
	// these patch ids. Both serve hm context, not hm query flags.
	Beads, ExcludePatchIDs []string
}

type Hit struct {
	Rank            int        `json:"rank"`
	Score           float64    `json:"score"`
	Kind            Kind       `json:"kind"`
	Rig             string     `json:"rig"`
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Body            string     `json:"body"`
	Truncated       bool       `json:"truncated"`
	Provenance      Provenance `json:"provenance"`
	ChildProvenance Provenance `json:"child_provenance"`
	Via             string     `json:"via,omitempty"` // related only: semantic | dep+semantic | dep
	// Reranked is true when the cross-encoder scored this answer. It is
	// false for a degraded answer (the GPU was busy past the call's
	// deadline: order and score are retrieval's fused rank alone) and for a
	// synthetic hit, which was never a candidate to score. Read it with
	// Synthetic; a hit false/false is a degraded one.
	Reranked bool `json:"reranked"`
	// Synthetic is true for a hit placed without scoring: a bead a change
	// names or an MR verdict pinned for it (hm context via ref|mr), or a
	// dependency neighbour appended after the scored hits (hm related via
	// dep). Score is 0 and Reranked says nothing about the GPU.
	Synthetic bool `json:"synthetic"`
	docID     int64
	chunkID   int64
	childText string
}

// SetIDs is how store fills the unexported ids; callers above store use
// the getters and never see row ids in JSON.
func (h *Hit) SetIDs(doc, chunk int64, childText string) {
	h.docID, h.chunkID, h.childText = doc, chunk, childText
}

func (h Hit) DocID() int64      { return h.docID }
func (h Hit) ChunkID() int64    { return h.chunkID }
func (h Hit) ChildText() string { return h.childText }
