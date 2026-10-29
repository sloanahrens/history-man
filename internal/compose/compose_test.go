package compose

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestEmbeddedFileMatchesContract(t *testing.T) {
	f := string(File())
	for _, want := range []string{"pgvector/pgvector:pg17", "hm-postgres", `"127.0.0.1:5433:5432"`, "hm-pgdata", "pg_isready"} {
		if !strings.Contains(f, want) {
			t.Fatalf("compose file lacks %q", want)
		}
	}
}

// TestPostgresIsPublishedOnLoopbackOnly: the database runs with the default
// hm:hm superuser, so its host port must never be published on every
// interface (a bare "5433:5432" binds 0.0.0.0 and ::), where anyone on the
// network could read and write the whole index (hm-chc).
func TestPostgresIsPublishedOnLoopbackOnly(t *testing.T) {
	f := string(File())
	if strings.Contains(f, `- "5433:5432"`) {
		t.Fatal("compose publishes Postgres on every interface (\"5433:5432\"): bind 127.0.0.1")
	}
	for _, line := range strings.Split(f, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- \"") && strings.Contains(trimmed, ":5432\"") && !strings.HasPrefix(trimmed, "- \"127.0.0.1:") {
			t.Fatalf("compose publishes Postgres beyond loopback: %s", trimmed)
		}
	}
}

func TestRepoRootCopyIsIdentical(t *testing.T) {
	root, err := os.ReadFile("../../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(root, File()) {
		t.Fatal("docker-compose.yml at the repo root has drifted from internal/compose/docker-compose.yml")
	}
}
