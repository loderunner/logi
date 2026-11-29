// Package synth makes synthetic JSONL application logs, for genlogs, tests and
// benchmarks.
//
// The output has nested objects, an array field, fields that appear on only
// some lines, about 2% out-of-order timestamps and about 0.1% lines that
// aren't JSON.
package synth

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"time"
	"uuid"
)

// Options controls what Write and Stream produce.
type Options struct {
	// Size is the approximate number of bytes Write produces. It stops at the
	// first line boundary past Size.
	Size int64
	// Seed makes the output deterministic, except for request IDs and, in
	// Stream, the timestamps.
	Seed uint64
	// Start is the timestamp of the first line. The zero value means the
	// current time. Write advances it by simulated gaps. Stream fixes the
	// offset between Start and the current time when it begins, and keeps that
	// offset as the real clock runs.
	Start time.Time
	// Rate is the average number of lines per second Stream produces.
	Rate float64
}

// The info types and entry are the shape of one JSON log line. Their json tags
// are the field names.
type httpInfo struct {
	Method    string  `json:"method"`
	Path      string  `json:"path"`
	Status    int     `json:"status"`
	LatencyMS float64 `json:"latency_ms"`
	Bytes     int     `json:"bytes"`
}

type userInfo struct {
	ID   int    `json:"id"`
	Plan string `json:"plan"`
}

type errInfo struct {
	Type  string `json:"type"`
	Stack string `json:"stack"`
}

type dbInfo struct {
	Query      string  `json:"query"`
	Rows       int     `json:"rows"`
	DurationMS float64 `json:"duration_ms"`
}

type entry struct {
	Time      string    `json:"time"`
	Level     string    `json:"level"`
	Msg       string    `json:"msg"`
	Service   string    `json:"service"`
	Host      string    `json:"host"`
	HTTP      *httpInfo `json:"http,omitzero"`
	RequestID string    `json:"request_id"`
	User      *userInfo `json:"user,omitzero"`
	TraceID   string    `json:"trace_id,omitzero"`
	SpanID    string    `json:"span_id,omitzero"`
	Error     *errInfo  `json:"error,omitzero"`
	DB        *dbInfo   `json:"db,omitzero"`
	Tags      []string  `json:"tags,omitzero"`
}

// The tables that makeEntry and makeMsg pick from. A value that is repeated
// is picked more often, which skews the output the way real traffic is skewed.
var (
	services = []string{
		"api", "billing", "auth", "search", "checkout", "inventory",
		"notifications", "gateway", "reports", "users", "media", "jobs",
	}
	methods  = []string{"GET", "GET", "GET", "GET", "POST", "PUT", "DELETE"}
	statuses = []int{
		200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200, 200,
		200, 200, 201, 204, 301, 304, 400, 401, 403, 404, 404, 409,
		429, 500, 502, 503,
	}
	plans  = []string{"free", "free", "free", "pro", "pro", "enterprise"}
	errTys = []string{
		"TimeoutError", "ConnectionReset", "ValidationError",
		"NotFound", "PermissionDenied", "DeadlockDetected",
	}
	tagSet = []string{"canary", "beta", "eu-west", "us-east", "batch", "retry"}
	msgs   = []string{
		"request completed",
		"request started",
		"cache miss for key %s",
		"cache hit for key %s",
		"upstream timeout after %dms",
		"connection reset by peer",
		"user %d logged in",
		"user %d logged out",
		"payment authorized for order %d",
		"payment declined for order %d",
		"retrying job %d attempt %d",
		"rate limit exceeded for client %s",
		"slow query detected",
		"feature flag %s evaluated",
		"session expired",
		"websocket closed with code %d",
		"failed to decode payload",
		"scheduled task finished in %dms",
		"invalid token signature",
		"queue depth is %d",
	}
)

// generator produces log lines. A line's timestamp comes from the caller, so
// Write can simulate a clock and Stream can use the real one.
type generator struct {
	r     *rand.Rand
	stack string
}

// newGenerator returns a generator whose choices follow seed.
func newGenerator(seed uint64) *generator {
	return &generator{
		r:     rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		stack: strings.Repeat("at handler.go:42\\n", 12),
	}
}

// line returns one newline-terminated line stamped t, except that about 2% of
// the JSON lines are stamped up to five seconds earlier, to arrive out of
// order. About 0.1% of the lines are plain text instead of JSON.
func (g *generator) line(t time.Time) ([]byte, error) {
	if g.r.IntN(1000) == 0 {
		return fmt.Appendf(
			nil,
			"panic: runtime error at %s\n",
			t.Format(time.RFC3339Nano),
		), nil
	}

	b, err := json.Marshal(makeEntry(g.r, t, g.stack))
	if err != nil {
		return nil, fmt.Errorf("marshal entry: %w", err)
	}

	return append(b, '\n'), nil
}

// Write writes synthetic log lines to w, as fast as it can, until about
// opts.Size bytes have been written. The timestamps start at opts.Start and
// advance by a random gap of up to 40 ms per line.
func Write(w io.Writer, opts Options) error {
	g := newGenerator(opts.Seed)
	bw := bufio.NewWriterSize(w, 1<<20)

	t := opts.Start
	if t.IsZero() {
		t = time.Now().UTC()
	}

	var written int64
	for written < opts.Size {
		t = t.Add(time.Duration(g.r.IntN(40_000)) * time.Microsecond)

		b, err := g.line(t)
		if err != nil {
			return err
		}

		n, err := bw.Write(b)
		if err != nil {
			return fmt.Errorf("write line: %w", err)
		}

		written += int64(n)
	}

	err := bw.Flush()
	if err != nil {
		return fmt.Errorf("flush: %w", err)
	}

	return nil
}

// Stream writes one line at a time to w until ctx is done. Each line is stamped
// with the current time plus a fixed offset, which is zero unless opts.Start is
// set. The gaps between lines are exponentially distributed around 1/opts.Rate
// seconds, so the output is bursty like a real service. It does not buffer, so
// a reader sees each line as soon as it is written.
func Stream(ctx context.Context, w io.Writer, opts Options) error {
	g := newGenerator(opts.Seed)

	var offset time.Duration
	if !opts.Start.IsZero() {
		offset = time.Until(opts.Start)
	}

	for {
		gap := time.Duration(
			g.r.ExpFloat64() / opts.Rate * float64(time.Second),
		)

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(gap):
		}

		b, err := g.line(time.Now().Add(offset).UTC())
		if err != nil {
			return err
		}

		_, err = w.Write(b)
		if err != nil {
			return fmt.Errorf("write line: %w", err)
		}
	}
}

// makeEntry returns the entry for a line at t. Each optional group of fields
// appears with its own probability, so that some fields are on only some lines.
func makeEntry(r *rand.Rand, t time.Time, stack string) entry {
	ts := t
	if r.IntN(50) == 0 {
		ts = t.Add(-time.Duration(r.IntN(5000)) * time.Millisecond)
	}

	level := "info"
	switch p := r.IntN(100); {
	case p < 4:
		level = "error"
	case p < 12:
		level = "warn"
	case p < 22:
		level = "debug"
	}

	e := entry{
		Time:      ts.Format(time.RFC3339Nano),
		Level:     level,
		Msg:       makeMsg(r),
		Service:   services[r.IntN(len(services))],
		Host:      fmt.Sprintf("web-%02d", r.IntN(50)),
		RequestID: uuid.NewV4().String(),
	}

	if r.IntN(100) < 85 {
		e.HTTP = &httpInfo{
			Method:    methods[r.IntN(len(methods))],
			Path:      fmt.Sprintf("/api/v1/%s/%d", e.Service, r.IntN(500)),
			Status:    statuses[r.IntN(len(statuses))],
			LatencyMS: float64(r.IntN(200_000)) / 100,
			Bytes:     r.IntN(100_000),
		}
	}

	if r.IntN(100) < 70 {
		e.User = &userInfo{
			ID:   r.IntN(50_000) + 1,
			Plan: plans[r.IntN(len(plans))],
		}
	}

	if r.IntN(100) < 60 {
		e.TraceID = fmt.Sprintf("%016x%016x", r.Uint64(), r.Uint64())
		e.SpanID = fmt.Sprintf("%016x", r.Uint64())
	}

	if level == "error" {
		e.Error = &errInfo{
			Type:  errTys[r.IntN(len(errTys))],
			Stack: stack,
		}
	}

	if r.IntN(100) < 15 {
		e.DB = &dbInfo{
			Query:      "SELECT * FROM orders WHERE customer_id = $1",
			Rows:       r.IntN(1000),
			DurationMS: float64(r.IntN(50_000)) / 100,
		}
	}

	if r.IntN(100) < 10 {
		e.Tags = []string{
			tagSet[r.IntN(len(tagSet))],
			tagSet[r.IntN(len(tagSet))],
		}
	}

	return e
}

// makeMsg returns a message from msgs with its verbs filled in: a key for %s,
// a number for any other verb.
func makeMsg(r *rand.Rand) string {
	m := msgs[r.IntN(len(msgs))]
	n := strings.Count(m, "%")
	if n == 0 {
		return m
	}

	args := make([]any, n)
	verbs := strings.Split(m, "%")[1:]
	for i, v := range verbs {
		if strings.HasPrefix(v, "s") {
			args[i] = fmt.Sprintf("k%d", r.IntN(10_000))
			continue
		}

		args[i] = r.IntN(10_000)
	}

	return fmt.Sprintf(m, args...)
}
