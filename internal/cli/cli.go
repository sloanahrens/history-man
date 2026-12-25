// Package cli is hm's command surface. Every command is registered by name,
// receives already-split args, and reports failure through ExitError so the
// exit code is the contract, never a printed string.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/sloanahrens/history-man/internal/query"

	// Side-effect import: registering the real providers is what makes the
	// names in config.Default() resolve at runtime. Tests import provider/stub
	// directly and never see these.
	_ "github.com/sloanahrens/history-man/internal/provider/register"
)

// Version is stamped at build time via -ldflags "-X ...cli.Version=".
var Version = "dev"

type Output struct {
	JSON bool
	W    io.Writer
	ErrW io.Writer // advisory stderr lines; nil writes nothing
}

// warn writes one advisory line to stderr; a nil ErrW writes nothing.
func (o *Output) warn(line string) {
	if o.ErrW != nil {
		fmt.Fprintln(o.ErrW, line)
	}
}

// interactiveDeadline is how long query and related wait before they degrade
// to an unreranked answer. loadtest.sh at 6 concurrent callers (2026-10-05):
// 5 s degraded 6 of 18 answers (p95 5.06 s); 8 s degraded none (p95 7.26 s).
// At 12 callers 8 s cut degraded answers from 24 of 36 to 16 of 36.
const interactiveDeadline = 8 * time.Second

func (o *Output) Print(v any) error {
	if o.JSON {
		enc := json.NewEncoder(o.W)
		enc.SetIndent("", "  ")
		return enc.Encode(v)
	}
	_, err := fmt.Fprintln(o.W, v)
	return err
}

type ExitError struct {
	Code int
	Err  error
}

func (e ExitError) Error() string { return e.Err.Error() }
func (e ExitError) Unwrap() error { return e.Err }

// degradedMarker heads a text answer whose hits the cross-encoder never
// scored: the GPU was busy past the call's deadline, so the order and scores
// are retrieval's fused rank alone.
const degradedMarker = "(unreranked: busy)"

// markDegraded heads a text answer with degradedMarker when the call
// degraded: the cross-encoder never ran, so order and scores are retrieval's
// fused rank alone. The call's outcome decides, not the first hit: a
// synthetic hit heads many answers (a pinned ref in context, a dependency
// neighbour in related) and its reranked:false says nothing about the GPU.
func markDegraded(w io.Writer, tr *query.Trace) {
	if tr != nil && tr.Outcome == query.OutcomeDegraded {
		fmt.Fprintln(w, degradedMarker)
	}
}

type Func func(ctx context.Context, args []string, out *Output) error

var commands = map[string]Func{}

func Register(name string, fn Func) { commands[name] = fn }

func usage(w io.Writer) {
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintf(w, "usage: hm <command> [--json] [flags]\ncommands: %s\n", strings.Join(names, " "))
}

// stripJSON removes --json from anywhere in args so subcommands need not
// declare it.
func stripJSON(args []string) ([]string, bool) {
	rest := args[:0:0]
	found := false
	for _, a := range args {
		if a == "--json" {
			found = true
			continue
		}
		rest = append(rest, a)
	}
	return rest, found
}

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	name, rest := args[0], args[1:]
	fn, ok := commands[name]
	if !ok {
		fmt.Fprintf(stderr, "hm: unknown command %q\n", name)
		usage(stderr)
		return 2
	}
	rest, jsonOut := stripJSON(rest)
	out := &Output{JSON: jsonOut, W: stdout, ErrW: stderr}
	err := fn(context.Background(), rest, out)
	if err == nil {
		return 0
	}
	var ee ExitError
	if errors.As(err, &ee) {
		fmt.Fprintf(stderr, "hm %s: %v\n", name, ee.Err)
		return ee.Code
	}
	fmt.Fprintf(stderr, "hm %s: %v\n", name, err)
	return 2
}

func init() {
	Register("version", func(ctx context.Context, args []string, out *Output) error {
		if out.JSON {
			return out.Print(map[string]string{"version": Version})
		}
		return out.Print("hm " + Version)
	})
}
