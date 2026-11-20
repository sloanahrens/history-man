package provider

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sloanahrens/history-man/internal/config"
)

func TestNewStubByName(t *testing.T) {
	e, err := NewEmbedder(config.Provider{Provider: "stub", Model: "stub", Dim: 8})
	if err != nil || e.Dim() != 8 {
		t.Fatalf("err %v", err)
	}
	if _, err := NewReranker(config.Provider{Provider: "stub"}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewEmbedder(config.Provider{Provider: "nope"}); err == nil {
		t.Fatal("unknown provider must error")
	}
}

func TestErrDailyCap(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		wantDaily bool
		wantNoKey bool
	}{
		{"wrapped daily cap", fmt.Errorf("jev: spent $0.60 of $0.50 today: %w", ErrDailyCap), true, false},
		{"bare daily cap", ErrDailyCap, true, false},
		{"no key is not a cap", ErrNoKey, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := errors.Is(c.err, ErrDailyCap); got != c.wantDaily {
				t.Fatalf("errors.Is(%v, ErrDailyCap) = %v, want %v", c.err, got, c.wantDaily)
			}
			if got := errors.Is(c.err, ErrNoKey); got != c.wantNoKey {
				t.Fatalf("errors.Is(%v, ErrNoKey) = %v, want %v", c.err, got, c.wantNoKey)
			}
		})
	}
}
