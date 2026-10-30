package beads

import (
	"bytes"
	"encoding/json"
)

// UnwrapEnvelope returns the payload of a `bd --json` result, whichever shape
// the installed bd prints. Older bd printed the payload bare; the bd of
// be-bxjn wraps it as {"schema_version": N, "data": <payload>}. Every reader
// here asks for the same payload either way, so the wrapper is stripped before
// the decode rather than each reader learning both shapes.
//
// Only a complete envelope is unwrapped: the object must hold exactly
// schema_version and a data that is a JSON array. Anything else comes back as
// it came, so the caller's own decode into a slice fails and reports the shape
// it got: an object that merely carries a data key, a schema_version with no
// data, a null or object data, an unknown extra key, and above all an envelope
// with a pagination block. A pagination block marks a truncated page, and the
// sync tombstones every stored id a listing omits, so a partial listing must
// fail closed instead of reading as the whole (hm passes --limit 0, so a
// pagination block means something is wrong).
func UnwrapEnvelope(raw []byte) []byte {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw
	}
	if len(obj) != 2 {
		return raw
	}
	data, ok := obj["data"]
	if !ok {
		return raw
	}
	if _, ok := obj["schema_version"]; !ok {
		return raw
	}
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		return raw
	}
	return data
}
