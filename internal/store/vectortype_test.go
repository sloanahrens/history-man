package store

import "testing"

func TestVectorTypeBoundaries(t *testing.T) {
	for dim, want := range map[int]string{1: "vector", 2000: "vector", 2001: "halfvec", 4000: "halfvec", 4001: "", 0: "", -1: ""} {
		got, err := vectorType(dim)
		if got != want || (want == "") != (err != nil) {
			t.Errorf("vectorType(%d) = %q, %v; want %q", dim, got, err, want)
		}
	}
}
