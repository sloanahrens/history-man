// Package health probes the model runtimes hm depends on but never starts.
// hm up and hm status report them in the same shape.
package health

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/sloanahrens/history-man/internal/config"
	"github.com/sloanahrens/history-man/internal/provider/jev"
)

// Runtime is one model runtime's health. Status is the stable field for
// machines: ok, unreachable, key-missing (jev as a composite provider's
// primary, with no usable key file), or skipped (a provider with nothing to
// reach, such as stub).
type Runtime struct {
	Status   string `json:"status"`
	Provider string `json:"provider"`
	URL      string `json:"url,omitempty"`
	Error    string `json:"error,omitempty"`
	Hint     string `json:"hint,omitempty"`
}

const (
	OK          = "ok"
	Unreachable = "unreachable"
	Skipped     = "skipped"
	KeyMissing  = "key-missing"
)

// paths maps a provider to the endpoint that answers 2xx once it can
// serve, and the hint for starting it.
var paths = map[string]struct{ path, hint string }{
	"ollama":   {"/api/tags", "brew services start ollama"},
	"llamacpp": {"/health", "make rerank-serve; see docs/spikes/2026-09-rerank-runtime.md"},
}

// CheckRerank probes the rerank block: its one runtime, or for a composite
// provider (jev+llamacpp) the primary and then the fallback. A primary
// that is jev reads key-missing, not unreachable: it has no endpoint hm
// probes, and the fallback still answers.
func CheckRerank(ctx context.Context, c *http.Client, p config.Provider) (primary Runtime, fallback *Runtime) {
	fb, composite := p.Fallback()
	primary = Check(ctx, c, p.Primary())
	if !composite {
		return primary, nil
	}
	if primary.Status == Unreachable && primary.Provider == "jev" {
		primary.Status = KeyMissing
	}
	f := Check(ctx, c, fb)
	return primary, &f
}

// Check probes p's runtime with c. Jev has no health endpoint; it reads
// unreachable when no usable key file is there to send.
func Check(ctx context.Context, c *http.Client, p config.Provider) Runtime {
	r := Runtime{Provider: p.Provider, URL: p.URL}
	if p.Provider == "jev" {
		r.URL = ""
		if err := jev.KeyPresent(); err != nil {
			r.Status, r.Error, r.Hint = Unreachable, err.Error(), "create ~/.config/gt/jev.env with JEV_API_KEY=<key>, mode 600"
			return r
		}
		r.Status = OK
		return r
	}
	h, ok := paths[p.Provider]
	if !ok {
		r.Status, r.URL = Skipped, ""
		return r
	}
	if err := Probe(ctx, c, p.URL+h.path); err != nil {
		r.Status, r.Error, r.Hint = Unreachable, err.Error(), h.hint
		return r
	}
	r.Status = OK
	return r
}

// Probe GETs target and treats anything but a 2xx as unhealthy — a runtime
// that answers 503 while loading its model is not ready.
func Probe(ctx context.Context, c *http.Client, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}
