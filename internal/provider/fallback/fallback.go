// Package fallback is a reranker that tries a primary and, when the primary
// fails for any reason of its own, answers from a second one. A hosted
// primary (jev) being unreachable, unkeyed or erroring then costs a query
// nothing but a log line.
package fallback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/sloanahrens/history-man/internal/provider"
)

var _ provider.Reranker = (*Reranker)(nil)

// DefaultPrimaryTimeout bounds the primary so a hung one leaves the fallback
// time inside hm's 8s interactive deadline.
const DefaultPrimaryTimeout = 4 * time.Second

// The failure classes a log line names.
const (
	ClassNoKey    = "no-key"
	ClassDailyCap = "daily-cap"
	ClassRefused  = "connection-refused"
	ClassTimeout  = "timeout"
	ClassHTTP5xx  = "http-5xx"
	ClassHTTP4xx  = "http-4xx"
	ClassNetwork  = "network"
	ClassOther    = "error"
	logLineFormat = "hm: rerank: %s failed (%s) after %dms; answering from %s\n"
)

type Reranker struct {
	Primary, Secondary provider.Reranker
	// PrimaryName and SecondaryName name the two in log lines and in Answered.
	PrimaryName, SecondaryName string
	// PrimaryTimeout bounds one primary call; zero means DefaultPrimaryTimeout.
	PrimaryTimeout time.Duration
	// Log receives one line per fallback; nil means os.Stderr, where hm's
	// other query-time warnings go.
	Log io.Writer

	mu       sync.Mutex
	answered string
	// primaryCalls and secondaryCalls count the calls each provider answered.
	// Answered alone names only the last one, so a run in which the primary
	// answered most calls and fell back on one would otherwise read as
	// primary-only.
	primaryCalls, secondaryCalls int
}

// Rerank scores with the primary and, when it fails, with the secondary. A
// caller whose own context is done gets the primary's error: the secondary
// would have no time either, and the query layer reads that as an overrun.
func (r *Reranker) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	timeout := r.PrimaryTimeout
	if timeout <= 0 {
		timeout = DefaultPrimaryTimeout
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	start := time.Now()
	scores, err := r.Primary.Rerank(pctx, query, docs)
	cancel()
	if err == nil {
		r.setAnswered(r.PrimaryName, true)
		return scores, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	w := r.Log
	if w == nil {
		w = os.Stderr
	}
	fmt.Fprintf(w, logLineFormat, r.PrimaryName, Class(err), time.Since(start).Milliseconds(), r.SecondaryName)
	scores, serr := r.Secondary.Rerank(ctx, query, docs)
	if serr != nil {
		return nil, fmt.Errorf("%w; fallback %s: %v", err, r.SecondaryName, serr)
	}
	r.setAnswered(r.SecondaryName, false)
	return scores, nil
}

// Redact forwards to the primary: only a hosted primary rewrites text, and the
// text it rewrites is the text the secondary would be sent too. Without the
// forward the query path would not see the switch through this wrapper, and a
// passage could be cut before it was scrubbed.
func (r *Reranker) Redact(text string) string {
	if red, ok := r.Primary.(provider.Redactor); ok {
		return red.Redact(text)
	}
	return text
}

// setAnswered records who answered: by the primary flag rather than by
// comparing names, which would misattribute a pair that share one.
func (r *Reranker) setAnswered(name string, primary bool) {
	r.mu.Lock()
	r.answered = name
	if primary {
		r.primaryCalls++
	} else {
		r.secondaryCalls++
	}
	r.mu.Unlock()
}

// Counts returns how many calls each of the two providers answered: a
// measurement that must be answered by the primary across a whole run reads
// the secondary count, which Answered cannot give.
func (r *Reranker) Counts() (primary, secondary int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.primaryCalls, r.secondaryCalls
}

// Answered names the provider that scored the last call; the primary before
// any call.
func (r *Reranker) Answered() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.answered == "" {
		return r.PrimaryName
	}
	return r.answered
}

// Model is the model of the provider that answered the last call.
func (r *Reranker) Model() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.answered == r.SecondaryName && r.answered != "" {
		return r.Secondary.Model()
	}
	return r.Primary.Model()
}

// Class names why err happened, in a word a log reader can count: no-key,
// daily-cap, connection-refused, timeout, http-5xx, http-4xx, network or
// error. daily-cap is the hosted primary's own refusal to post once its spend
// today reached the cap; it is checked before the transport shapes because it
// is the provider's answer, not a failed request.
func Class(err error) string {
	var status *provider.StatusError
	var netErr net.Error
	switch {
	case errors.Is(err, provider.ErrNoKey):
		return ClassNoKey
	case errors.Is(err, provider.ErrDailyCap):
		return ClassDailyCap
	case errors.Is(err, syscall.ECONNREFUSED):
		return ClassRefused
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return ClassTimeout
	case errors.As(err, &status) && status.Code >= 500:
		return ClassHTTP5xx
	case errors.As(err, &status):
		return ClassHTTP4xx
	case errors.As(err, &netErr):
		return ClassNetwork
	}
	return ClassOther
}
