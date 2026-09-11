package provider

import (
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
