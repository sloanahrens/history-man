package store

// VectorQuery exposes vectorQuery's SQL (no filters) to external tests.
func VectorQuery(mdl string, dim int) string {
	typ, err := vectorType(dim)
	if err != nil {
		panic(err)
	}
	return vectorQuery(mdl, typ, dim, "d.deleted_at is null")
}
