package beads

import "encoding/json"

// UnwrapEnvelope returns the payload of a `bd --json` result, whichever shape
// the installed bd prints. Older bd printed the payload bare; the bd of
// be-bxjn wraps it as {"schema_version": N, "data": <payload>}, with a
// "pagination" object beside data on a truncated page. Every reader here asks
// for the same payload either way, so the wrapper is stripped before the
// decode rather than each reader learning both shapes.
//
// Only a real envelope is unwrapped: the object must hold schema_version and
// data and nothing but those two and pagination. Anything else — a bare array,
// an object that merely carries a data key, a schema_version with no data —
// comes back as it came, so the caller's own decode reports the shape it got
// instead of reading some field of it as the payload.
func UnwrapEnvelope(raw []byte) []byte {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw
	}
	for k := range obj {
		switch k {
		case "schema_version", "data", "pagination":
		default:
			return raw
		}
	}
	data, ok := obj["data"]
	if !ok {
		return raw
	}
	if _, ok := obj["schema_version"]; !ok {
		return raw
	}
	return data
}
