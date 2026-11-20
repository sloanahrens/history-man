// Package jev reranks through TypeSafe's Jev model. One POST to /v1/systemone
// carries the query and every candidate as the state, with one Noul question
// per candidate ("Candidate <n> answers the query"); the probability Jev
// returns for each Noul is that candidate's score.
//
// The API key comes from a 0600 env file (see KeyPaths) and appears in neither
// errors nor logs. With Scrub set, the query and each passage are rewritten by
// Scrub before they are sent, so a secret in indexed text does not reach the
// hosted service either. Every request appends a token-count line to the
// town's jev usage ledger, in the shape gastown's internal/jev writes, so
// `gt jev spend` prices hm's calls. hm cannot import gastown (separate
// module), so the client here is the small part of it a reranker needs.
package jev

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sloanahrens/history-man/internal/provider"
)

var _ provider.Reranker = (*Reranker)(nil)

const (
	// DefaultModel is the pinned model; "jev-latest" would move under the
	// caller.
	DefaultModel = "jev-1.13.0"

	// DefaultURL is the endpoint a config with no url uses.
	DefaultURL = "https://api.typesafe.ai/v1/systemone"

	// Caller names hm in the usage ledger.
	Caller = "hm-rerank"

	// MaxCandidates caps the candidates in one request; more go in further
	// requests.
	MaxCandidates = 40

	// MaxCandidateRunes cuts each candidate text before it is sent.
	MaxCandidateRunes = 1500

	// callTimeout bounds one request, connect to last body byte.
	callTimeout = 30 * time.Second

	// maxBody caps how much of a response is read; maxMessage caps the server
	// error text carried in an error.
	maxBody    = 1 << 20
	maxMessage = 200

	// maxRetryAfter caps how long a 429 may make the one retry wait.
	maxRetryAfter = callTimeout

	// The names a key file may hold the key under, in order. gastown's own
	// key file, which this one is shared with, uses TYPESAFE_API_KEY.
	envKeyPrimary  = "JEV_API_KEY"
	envKeyTypesafe = "TYPESAFE_API_KEY"
)

type Reranker struct {
	// URL is the endpoint; empty means DefaultURL.
	URL       string
	ModelName string
	// Scrub replaces secrets in the query and each passage with a placeholder
	// before they are posted (see Scrub). Off, the request is byte for byte
	// what it was before the switch existed.
	Scrub bool

	// KeyPaths overrides where the key is searched; nil means KeyPaths().
	KeyPaths []string
	// LedgerPath overrides the usage ledger; empty means LedgerPath().
	LedgerPath string
	// Warnings receives a usage-ledger write failure; nil means os.Stderr.
	Warnings io.Writer
	// HTTPClient overrides the client; nil means a plain http.Client.
	HTTPClient *http.Client
	// Wait pauses for a 429's Retry-After; nil waits on a timer. Tests set it
	// so they neither sleep nor depend on the clock.
	Wait func(ctx context.Context, d time.Duration) error

	// DailyCapUSD is the ceiling, in dollars, on one local day's reranking;
	// zero means DefaultDailyCapUSD.
	DailyCapUSD float64
	// USDPerBillionTokens prices a billion input and output tokens; zero means
	// DefaultUSDPerBillionTokens.
	USDPerBillionTokens float64
	// Now supplies the time a day boundary is counted from; nil means
	// time.Now. Tests set it so the boundary does not depend on the clock.
	Now func() time.Time

	mu        sync.Mutex
	key       string
	calls     int
	capWarned bool
}

func (r *Reranker) Model() string {
	if r.ModelName == "" {
		return DefaultModel
	}
	return r.ModelName
}

// Redact returns text as rerankBatch sends it: scrubbed with Scrub set and
// unchanged without it. Query applies it before it cuts a passage to its
// window, so a secret that straddles the cut is rewritten whole rather than
// posted as its first few characters (see provider.Redactor).
func (r *Reranker) Redact(text string) string {
	if !r.Scrub {
		return text
	}
	return Scrub(text)
}

// Calls counts the Rerank calls that were answered: a measurement (hm eval
// --scrub-compare) has to tell "the hosted reranker scored nothing" from "the
// hosted reranker was never asked".
func (r *Reranker) Calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

// dailyCap is DailyCapUSD, or DefaultDailyCapUSD when it is zero.
func (r *Reranker) dailyCap() float64 {
	if r.DailyCapUSD == 0 {
		return DefaultDailyCapUSD
	}
	return r.DailyCapUSD
}

// usdPerBillion is USDPerBillionTokens, or DefaultUSDPerBillionTokens when it
// is zero.
func (r *Reranker) usdPerBillion() float64 {
	if r.USDPerBillionTokens == 0 {
		return DefaultUSDPerBillionTokens
	}
	return r.USDPerBillionTokens
}

// now is the clock a day boundary is counted from: Now, or time.Now when nil.
func (r *Reranker) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

// warnCapUnreadable writes, at most once per Reranker, that the daily cap
// could not be checked because the usage ledger could not be read. A cap check
// that cannot run is not one that passed, so the rerank proceeds without it
// and says so; warning on every call would bury the line in a long run.
func (r *Reranker) warnCapUnreadable(err error) {
	r.mu.Lock()
	first := !r.capWarned
	r.capWarned = true
	r.mu.Unlock()
	if !first {
		return
	}
	w := r.Warnings
	if w == nil {
		w = os.Stderr
	}
	fmt.Fprintf(w, "hm: jev rerank: the usage ledger could not be read for the daily cap: %v\n", err)
}

type candidate struct {
	N    int    `json:"n"`
	Text string `json:"text"`
}

type state struct {
	Query      string      `json:"query"`
	Candidates []candidate `json:"candidates"`
}

type question struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
}

type request struct {
	State     state               `json:"state"`
	Model     string              `json:"model"`
	Questions map[string]question `json:"questions"`
}

type answer struct {
	Type string   `json:"type"`
	Noul *float64 `json:"noul"`
}

type response struct {
	Answers map[string]answer `json:"answers"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// Rerank returns one score per doc, in doc order: Jev's probability that the
// doc answers the query. Docs go out MaxCandidates to a request.
func (r *Reranker) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	if len(docs) == 0 {
		return nil, nil
	}
	key, err := r.apiKey()
	if err != nil {
		return nil, err
	}
	// Today's own spend is measured before the first request, so a day at its
	// cap costs no call. A ledger that cannot be read does not stop the
	// rerank: it is not a refusal, only a cap check that did not run, and the
	// rerank says so once (see warnCapUnreadable).
	ledger := r.LedgerPath
	if ledger == "" {
		ledger = LedgerPath()
	}
	if spent, err := spentToday(ledger, r.now(), r.usdPerBillion()); err == nil {
		if spent >= r.dailyCap() {
			return nil, fmt.Errorf("jev: spent $%.2f of $%.2f today: %w", spent, r.dailyCap(), provider.ErrDailyCap)
		}
	} else {
		r.warnCapUnreadable(err)
	}
	scores := make([]float64, 0, len(docs))
	for start := 0; start < len(docs); start += MaxCandidates {
		end := min(start+MaxCandidates, len(docs))
		batch, err := r.rerankBatch(ctx, key, query, docs[start:end])
		if err != nil {
			return nil, err
		}
		scores = append(scores, batch...)
	}
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	return scores, nil
}

// rerankBatch makes one request for docs. Candidate numbers run from 1 within
// the request; the numbered instruction is how the model tells candidates
// apart, since the question ids are not shown to it.
func (r *Reranker) rerankBatch(ctx context.Context, key, query string, docs []string) ([]float64, error) {
	query = r.Redact(query)
	req := request{
		State:     state{Query: query, Candidates: make([]candidate, len(docs))},
		Model:     r.Model(),
		Questions: make(map[string]question, len(docs)),
	}
	for i, d := range docs {
		n := i + 1
		d = r.Redact(d)
		req.State.Candidates[i] = candidate{N: n, Text: capRunes(d, MaxCandidateRunes)}
		req.Questions[strconv.Itoa(n)] = question{
			Type:         "noul",
			Instructions: fmt.Sprintf("Candidate %d answers the query", n),
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("jev: encode request: %w", err)
	}

	data, err := r.post(ctx, key, body)
	var rl *rateLimitError
	if errors.As(err, &rl) {
		if werr := r.wait(ctx, rl.retryAfter); werr != nil {
			return nil, werr
		}
		data, err = r.post(ctx, key, body)
	}
	if err != nil {
		return nil, err
	}

	var out response
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("jev: model %s: decode response: %w", r.Model(), err)
	}
	scores := make([]float64, len(docs))
	for i := range docs {
		id := strconv.Itoa(i + 1)
		a, ok := out.Answers[id]
		switch {
		case !ok:
			return nil, fmt.Errorf("jev: model %s: no answer for candidate %s", r.Model(), id)
		case a.Type != "noul" || a.Noul == nil:
			return nil, fmt.Errorf("jev: model %s: candidate %s answer is not a noul value", r.Model(), id)
		case math.IsNaN(*a.Noul) || *a.Noul < 0 || *a.Noul > 1:
			return nil, fmt.Errorf("jev: model %s: candidate %s noul %v is outside 0 to 1", r.Model(), id, *a.Noul)
		}
		scores[i] = *a.Noul
	}
	r.record(out.Usage.InputTokens, out.Usage.OutputTokens)
	return scores, nil
}

// rateLimitError is a 429; retryAfter is zero when the header gave no usable
// delay.
type rateLimitError struct{ retryAfter time.Duration }

func (e *rateLimitError) Error() string { return "jev: rate limited (429)" }

func (e *rateLimitError) Unwrap() error {
	return &provider.StatusError{Code: http.StatusTooManyRequests}
}

func (r *Reranker) post(ctx context.Context, key string, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	url := r.URL
	if url == "" {
		url = DefaultURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, redact(fmt.Errorf("jev: build request: %w", err), key)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	client := r.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, redact(fmt.Errorf("jev: %s model %s: %w", url, r.Model(), err), key)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, redact(fmt.Errorf("jev: %s model %s: read: %w", url, r.Model(), err), key)
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, &rateLimitError{retryAfter: retryAfter(resp.Header)}
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, fmt.Errorf("jev: %s model %s: %w: %s",
			url, r.Model(), &provider.StatusError{Code: resp.StatusCode}, errorMessage(data, key))
	}
	return data, nil
}

func (r *Reranker) wait(ctx context.Context, d time.Duration) error {
	d = min(d, maxRetryAfter)
	if r.Wait != nil {
		return r.Wait(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retryAfter reads a 429's delay from retry-after-ms or Retry-After (whole
// seconds); zero when neither is a usable number.
func retryAfter(h http.Header) time.Duration {
	if d, ok := parseDelay(h.Get("retry-after-ms"), time.Millisecond); ok {
		return d
	}
	d, _ := parseDelay(h.Get("Retry-After"), time.Second)
	return d
}

func parseDelay(s string, unit time.Duration) (time.Duration, bool) {
	n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n >= float64(math.MaxInt64)/float64(unit) {
		return 0, false
	}
	return time.Duration(n * float64(unit)), true
}

// errorMessage extracts a short text from an error body: the "message",
// "error" or "detail" field of a JSON object when present, else the raw text.
func errorMessage(data []byte, key string) string {
	text := strings.TrimSpace(string(data))
	var obj map[string]any
	if json.Unmarshal(data, &obj) == nil {
		for _, k := range []string{"message", "error", "detail"} {
			if s, ok := obj[k].(string); ok && s != "" {
				text = s
				break
			}
		}
	}
	text = strings.ReplaceAll(text, key, "[redacted]")
	if len(text) > maxMessage {
		text = strings.ToValidUTF8(text[:maxMessage], "")
	}
	return text
}

func redact(err error, key string) error {
	if key == "" || !strings.Contains(err.Error(), key) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), key, "[redacted]"))
}

func capRunes(s string, n int) string {
	if len(s) <= n { // n runes are at least n bytes
		return s
	}
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n])
}

// KeyPaths returns the files the key is searched in, in order:
// $XDG_CONFIG_HOME/gt/jev.env, else ~/.config/gt/jev.env.
func KeyPaths() ([]string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("jev: resolve home for key file: %w", err)
		}
		dir = filepath.Join(home, ".config")
	}
	return []string{filepath.Join(dir, "gt", "jev.env")}, nil
}

// apiKey reads the key once. A missing file is an error naming the paths; a
// file group or other can read is refused so the key stays private. Reading is
// lazy so a config that selects jev still loads on a host with no key.
func (r *Reranker) apiKey() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.key != "" {
		return r.key, nil
	}
	paths := r.KeyPaths
	if paths == nil {
		var err error
		if paths, err = KeyPaths(); err != nil {
			return "", err
		}
	}
	key, err := lookupKey(paths)
	if err != nil {
		return "", err
	}
	r.key = key
	return key, nil
}

var errNoKey = errors.New("no key line")

// KeyPresent reports whether Rerank could read a key from the default key
// files now: nil when it could, else the error Rerank would return. It never
// returns the key.
func KeyPresent() error {
	paths, err := KeyPaths()
	if err != nil {
		return err
	}
	_, err = lookupKey(paths)
	return err
}

// lookupKey is the first key found in paths.
func lookupKey(paths []string) (string, error) {
	for _, p := range paths {
		key, err := readKeyFile(p)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNoKey) {
			continue
		}
		if err != nil {
			return "", err
		}
		return key, nil
	}
	return "", fmt.Errorf("jev: no %s line in %s (create it with mode 600): %w",
		envKeyPrimary, strings.Join(paths, " or "), provider.ErrNoKey)
}

// readKeyFile's errors name the path, never the key.
func readKeyFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("jev: key file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("jev: key file %s is not a regular file", path)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("jev: key file %s is mode %o; it must be 600 so the key stays private", path, perm)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("jev: read key file: %w", err)
	}
	for _, name := range []string{envKeyPrimary, envKeyTypesafe} {
		if v, ok := parseEnv(string(data), name); ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("jev: key file %s has no %s line: %w", path, envKeyPrimary, errNoKey)
}

// parseEnv returns the value of the first non-empty NAME=value line, with a
// leading "export " and one pair of surrounding quotes stripped.
func parseEnv(data, name string) (string, bool) {
	for line := range strings.SplitSeq(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != name {
			continue
		}
		v = strings.TrimSpace(v)
		if n := len(v); n >= 2 && (v[0] == '"' || v[0] == '\'') && v[n-1] == v[0] {
			v = v[1 : n-1]
		}
		if v != "" {
			return v, true
		}
	}
	return "", false
}

// LedgerRecord is one line of the usage ledger: gastown's shape plus the
// model. It holds token counts and nothing of the query or the answers.
type LedgerRecord struct {
	TS           time.Time `json:"ts"`
	Caller       string    `json:"caller"`
	Model        string    `json:"model"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
}

// LedgerPath is the town's usage ledger, <town>/.runtime/jev/usage.jsonl,
// where the town is $GT_TOWN_ROOT or ~/gt.
func LedgerPath() string {
	root := os.Getenv("GT_TOWN_ROOT")
	if root == "" {
		home, _ := os.UserHomeDir()
		root = filepath.Join(home, "gt")
	}
	return filepath.Join(root, ".runtime", "jev", "usage.jsonl")
}

// record appends one ledger line. It is best-effort: a failure warns and never
// costs the caller its scores.
func (r *Reranker) record(in, out int) {
	path := r.LedgerPath
	if path == "" {
		path = LedgerPath()
	}
	line, err := json.Marshal(LedgerRecord{
		TS: time.Now().UTC(), Caller: Caller, Model: r.Model(), InputTokens: in, OutputTokens: out,
	})
	if err == nil {
		err = appendLine(path, line)
	}
	if err != nil {
		w := r.Warnings
		if w == nil {
			w = os.Stderr
		}
		fmt.Fprintf(w, "jev: usage ledger %s: %v\n", path, err)
	}
}

func appendLine(path string, line []byte) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	return err
}
