// Package eval embeds the golden cases built into the hm binary.
package eval

import _ "embed"

//go:embed golden.jsonl
var golden []byte

// Golden returns the golden JSONL cases embedded in the binary.
func Golden() []byte { return golden }
