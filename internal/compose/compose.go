// Package compose owns the Postgres container. The compose file is embedded
// so `hm up` works from any cwd; the same file sits at the repo root for
// hand use.
package compose

import (
	"bytes"
	"context"
	_ "embed"
	"io"
	"os/exec"
)

//go:embed docker-compose.yml
var file []byte

func File() []byte { return file }

func run(ctx context.Context, w io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "docker", append([]string{"compose", "-p", "hm", "-f", "-"}, args...)...)
	cmd.Stdin = bytes.NewReader(file)
	cmd.Stdout, cmd.Stderr = w, w
	return cmd.Run()
}

// Up starts Postgres and waits for its healthcheck.
func Up(ctx context.Context, w io.Writer) error { return run(ctx, w, "up", "-d", "--wait") }

// Down stops the container and keeps the hm-pgdata volume.
func Down(ctx context.Context, w io.Writer) error { return run(ctx, w, "stop") }
