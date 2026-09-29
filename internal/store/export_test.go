package store

// VectorQuery exposes vectorQuery's SQL (no filters) to external tests.
func VectorQuery(mdl string, dim int) string { return vectorQuery(mdl, dim, "d.deleted_at is null") }
