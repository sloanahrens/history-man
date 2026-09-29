package compose

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestEmbeddedFileMatchesContract(t *testing.T) {
	f := string(File())
	for _, want := range []string{"pgvector/pgvector:pg17", "hm-postgres", `"5433:5432"`, "hm-pgdata", "pg_isready"} {
		if !strings.Contains(f, want) {
			t.Fatalf("compose file lacks %q", want)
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
