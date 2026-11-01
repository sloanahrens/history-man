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

// TestPostgresCarriesResourceLimits: the town runs a central Postgres with
// memory and CPU limits, and a container recreated from this file must keep
// them (hm-z9x). The file is read as text, so no Docker is needed.
func TestPostgresCarriesResourceLimits(t *testing.T) {
	f := string(File())
	for _, want := range []string{"    mem_limit: 6g\n", "    memswap_limit: 6g\n", "    cpus: 4\n"} {
		if !strings.Contains(f, want) {
			t.Errorf("compose file lacks the postgres limit line %q", strings.TrimSpace(want))
		}
	}
}

// publishedPorts returns every entry under a `ports:` key of the compose text,
// quotes stripped, in file order. An entry is a list item indented deeper than
// its `ports:` line; the scan ends at the first line that is not.
func publishedPorts(compose string) []string {
	var out []string
	inPorts, portsIndent := false, 0
	for _, line := range strings.Split(compose, "\n") {
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if inPorts {
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if indent > portsIndent && strings.HasPrefix(trimmed, "- ") {
				entry := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
				out = append(out, strings.Trim(entry, `"'`))
				continue
			}
			inPorts = false
		}
		if trimmed == "ports:" {
			inPorts, portsIndent = true, indent
		}
	}
	return out
}

// TestEveryPublishedPortIsOnLoopbackOnly: the database runs with the default
// hm:hm superuser, so no port the compose file publishes may bind every
// interface (a bare "5433:5432" binds 0.0.0.0 and ::), where anyone on the
// network could read and write the whole index (hm-chc). The rule covers every
// published port, quoted or not, not only the Postgres mapping, so a service
// added later cannot reopen it; the long map form is refused because this scan
// reads the short form only.
func TestEveryPublishedPortIsOnLoopbackOnly(t *testing.T) {
	ports := publishedPorts(string(File()))
	if len(ports) == 0 {
		t.Fatal("found no published ports: the scan no longer reads the compose file")
	}
	for _, p := range ports {
		if strings.Contains(p, ": ") || strings.HasSuffix(p, ":") {
			t.Errorf("published port %q is in the long form: use host_ip-free short form with an explicit 127.0.0.1: address", p)
			continue
		}
		if !strings.HasPrefix(p, "127.0.0.1:") && !strings.HasPrefix(p, "[::1]:") {
			t.Errorf("published port %q has no loopback host address: bind 127.0.0.1", p)
		}
	}
}

// TestPublishedPortScanReadsEveryShape pins the scan itself on the shapes that
// hide a wide binding: unquoted entries, single quotes, a second service and a
// comment between entries.
func TestPublishedPortScanReadsEveryShape(t *testing.T) {
	text := "services:\n  a:\n    ports:\n      - 5433:5432\n      # note\n      - '9000:9000'\n  b:\n    ports:\n      - \"127.0.0.1:1:1\"\n    image: x\n"
	got := strings.Join(publishedPorts(text), ",")
	if want := "5433:5432,9000:9000,127.0.0.1:1:1"; got != want {
		t.Errorf("publishedPorts = %q, want %q", got, want)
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
