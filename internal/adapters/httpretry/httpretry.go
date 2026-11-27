// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

// Package httpretry wraps an http.RoundTripper with retry-on-transient-failure
// semantics for safe reads: GET and HEAD requests may retry 502/503/504, 429
// Too Many Requests (honouring Retry-After), and DNS/connection errors.
// Mutations are sent once because these failures do not prove the server did
// not commit the request. The one exception is a mutation the caller marks
// with ReplayRefusedMutation, which may be replayed after an HTTP 500.
//
// The transport is safe for use as a drop-in replacement for
// http.DefaultTransport. Use it via:
//
//	client := httpretry.NewClient(30*time.Second, httpretry.NewTransport(httpretry.Config{}))
package httpretry

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/bits"

	// math/rand/v2 is deliberate: this package's only random use is
	// retry-backoff jitter in backoff(); not security-sensitive.
	// crypto/rand would burn entropy for a non-cryptographic purpose.
	"math/rand/v2" // nosemgrep: go.lang.security.audit.crypto.math_random.math-random-used
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/diggsweden/forge-ci/internal/domain/errs"
)

// Config tunes the retry behaviour. Zero values get safe defaults.
type Config struct {
	// MaxAttempts is the total number of request attempts including the
	// first. Zero → DefaultMaxAttempts.
	MaxAttempts int
	// BaseDelay is the initial backoff. Subsequent retries double until
	// MaxDelay. Zero → DefaultBaseDelay.
	BaseDelay time.Duration
	// MaxDelay caps the exponential backoff and is the longest Retry-After
	// wait that is honoured: a server asking for more ends the request with
	// its retry class at once. Zero → DefaultMaxDelay.
	MaxDelay time.Duration
	// MaxCumulativeDelay caps total time spent sleeping across all
	// retries. Zero → DefaultMaxCumulativeDelay.
	MaxCumulativeDelay time.Duration
	// Inner is the transport actually doing the requests. Tests inject
	// an httptest-backed transport; production leaves nil → http.DefaultTransport.
	Inner http.RoundTripper
	// Clock is the time source used for the retry wait and for
	// Retry-After Date parsing.
	// Tests inject a fake; production leaves nil → real clock.
	Clock Clock
	// RetryInternalServerErrors opts safe reads into HTTP 500 retries for
	// services which use that status for temporary failures. Mutations still
	// run once unless marked with ReplayRefusedMutation. The default policy
	// deliberately leaves HTTP 500 terminal.
	RetryInternalServerErrors bool
}

// Clock is the minimal interface the retry loop needs from a clock.
// Production wires the real clock; tests use a fake to make the waits
// instant while still observing the durations that were asked for.
//
// NewTimer rather than a blocking Sleep(d): the retry wait must lose a
// race against context cancellation (see Transport.sleep), and a
// blocking sleep cannot be interrupted. Returning a *time.Timer keeps
// Stop() available, so an abandoned wait releases its timer instead of
// leaving one armed for up to MaxDelay.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) *time.Timer
}

// Defaults applied when Config fields are left zero.
const (
	DefaultMaxAttempts        = 4
	DefaultBaseDelay          = 500 * time.Millisecond
	DefaultMaxDelay           = 30 * time.Second
	DefaultMaxCumulativeDelay = 90 * time.Second
)

// realClock is the production Clock backed by stdlib time.
type realClock struct{}

func (realClock) Now() time.Time                       { return time.Now() }
func (realClock) NewTimer(d time.Duration) *time.Timer { return time.NewTimer(d) }

// Transport is the http.RoundTripper that applies the retry policy.
type Transport struct {
	cfg Config
}

// NewTransport returns a Transport with the given configuration. Zero
// values in cfg get production defaults.
func NewTransport(cfg Config) *Transport {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = DefaultMaxAttempts
	}

	if cfg.BaseDelay <= 0 {
		cfg.BaseDelay = DefaultBaseDelay
	}

	if cfg.MaxDelay <= 0 {
		cfg.MaxDelay = DefaultMaxDelay
	}

	if cfg.MaxCumulativeDelay <= 0 {
		cfg.MaxCumulativeDelay = DefaultMaxCumulativeDelay
	}

	if cfg.Inner == nil {
		cfg.Inner = http.DefaultTransport
	}

	if cfg.Clock == nil {
		cfg.Clock = realClock{}
	}

	return &Transport{cfg: cfg}
}

// WithInternalServerErrorRetries derives a transport for services whose reads
// can transiently return HTTP 500. An existing retry transport is copied, not
// nested, preserving its clock and retry budgets without multiplying attempts;
// one inside a BoundedTransport is derived in place, so the bound still caps
// the whole retry loop. Other transports become the inner transport of the
// standard bounded policy.
func WithInternalServerErrorRetries(inner http.RoundTripper) http.RoundTripper {
	if bounded, ok := inner.(*BoundedTransport); ok {
		return NewBoundedTransport(bounded.timeout, WithInternalServerErrorRetries(bounded.next))
	}

	cfg := Config{Inner: inner}
	if existing, ok := inner.(*Transport); ok {
		cfg = existing.cfg
	}

	cfg.RetryInternalServerErrors = true

	return NewTransport(cfg)
}

// replayRefusedKey is the context key ReplayRefusedMutation stores under.
type replayRefusedKey struct{}

// ReplayRefusedMutation returns a context whose mutation a transport with
// RetryInternalServerErrors replays after an HTTP 500 answer, within the same
// attempt and delay bounds as a safe read. Every other status, and a transport
// failure, which leaves the server's outcome unknown, still ends the request at
// once. Mark only a mutation known to be safe to repeat after an HTTP 500,
// including when the server applied part or all of it before answering.
// HTTP 500 alone does not prove that nothing changed on the server.
func ReplayRefusedMutation(ctx context.Context) context.Context {
	return context.WithValue(ctx, replayRefusedKey{}, true)
}

// RoundTrip implements http.RoundTripper.
//
// Only GET and HEAD are retried, and a mutation marked with
// ReplayRefusedMutation on HTTP 500 alone. A request with a body is retryable
// only when net/http can recreate that body through GetBody. Other mutations
// require operation-specific idempotency or reconciliation and therefore pass
// through to the inner transport exactly once.
//
//nolint:cyclop // retry loop with one branch per backoff/abort/replay/result class.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !t.retryableRequest(req) {
		resp, err := t.cfg.Inner.RoundTrip(req)

		return resp, SafeError(err)
	}

	var (
		resp        *http.Response
		err         error
		cumulative  time.Duration
		retryReason string
	)

	for attempt := range t.cfg.MaxAttempts {
		// Rewind a request body on retries: net/http consumes the body
		// on the first send, so subsequent attempts need a fresh reader.
		if attempt > 0 && req.Body != nil && req.Body != http.NoBody {
			body, bodyErr := req.GetBody()
			if bodyErr != nil {
				return nil, SafeError(bodyErr)
			}

			req.Body = body
		}

		resp, err = t.cfg.Inner.RoundTrip(req)

		retryReason = t.retryDecision(req, resp, err)
		if retryReason == "" {
			return resp, SafeError(err)
		}

		if ctxErr := req.Context().Err(); ctxErr != nil {
			drainAndClose(resp)

			return nil, ctxErr
		}

		// A server that asks for a longer wait than this client allows is not
		// asked again: coming back after MaxDelay would be earlier than it
		// asked, and the attempts left could only fail the same way.
		limit := t.cfg.MaxDelay
		if deadline, ok := req.Context().Deadline(); ok {
			limit = min(limit, time.Until(deadline))
		}

		if wait, asked := t.retryAfterDelay(resp); asked && wait > limit {
			drainAndClose(resp)

			return nil, longWaitError(req, resp, wait, limit)
		}

		if attempt == t.cfg.MaxAttempts-1 {
			break
		}

		delay := t.computeDelay(attempt, resp)
		if cumulative+delay > t.cfg.MaxCumulativeDelay {
			break
		}

		// Drain + close only when another attempt will be made. The terminal
		// response is consumed once by the exhaustion path below.
		if resp != nil {
			drainAndClose(resp)
		}

		// Make the retry observable: a flaky-but-recovering downstream
		// is otherwise silent. Debug-gated, so it's noise-free normally
		// and visible under --log-level=debug.
		slog.Debug("http retry",
			"attempt", attempt+1, "max", t.cfg.MaxAttempts,
			"reason", retryReason, "delay", delay,
			"method", req.Method, "host", req.URL.Host)

		// Honour context cancellation while waiting.
		if !t.sleep(req.Context(), delay) {
			return nil, req.Context().Err()
		}

		cumulative += delay
	}

	if err != nil {
		return nil, SafeError(err)
	}
	// Permanent failure shape: surface a typed sentinel so callers can
	// distinguish "we retried, it's still not working" from a fresh 5xx.
	// Per the RoundTripper contract, when returning a non-nil error we
	// must not also return the response — drain + close it so the
	// connection can be reused.
	if resp != nil {
		if sentinel := retrySentinel(resp.StatusCode); sentinel != nil {
			drainAndClose(resp)

			return nil, exhaustedError(req, resp, sentinel)
		}
	}

	return resp, nil
}

// retrySentinel classifies a retryable status: a throttled request apart from
// an unavailable server. It is nil for any other status.
func retrySentinel(status int) error {
	switch status {
	case http.StatusTooManyRequests:
		return errs.ErrRateLimited
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return errs.ErrDependencyUnavailable
	}

	return nil
}

// exhaustedError names the request and terminal status behind a retry
// sentinel, so "rate limited" reaches the operator with what was throttled
// rather than as a bare class. Only the method and host are public diagnostics.
func exhaustedError(req *http.Request, resp *http.Response, sentinel error) error {
	return fmt.Errorf("%s %s: HTTP %d, retries exhausted: %w", req.Method, req.URL.Host, resp.StatusCode, sentinel)
}

// longWaitError is the same diagnostic for a request ended by its first
// answer: it names the wait the server asked for, so the operator knows when
// trying again can work.
func longWaitError(req *http.Request, resp *http.Response, wait, limit time.Duration) error {
	return fmt.Errorf("%s %s: HTTP %d, asked to wait %s, longer than the %s this client waits: %w",
		req.Method, req.URL.Host, resp.StatusCode, wait.Truncate(time.Second), limit, retrySentinel(resp.StatusCode))
}

// SafeError omits request and cause text from the rendered diagnostic while
// preserving the cause for errors.Is/errors.As classification. Apply it after
// http.Client.Do when a URL is sensitive: the client adds a URL-bearing error
// outside the transport even when the transport's own diagnostic is safe.
func SafeError(err error) error {
	if err == nil {
		return nil
	}

	return transportError{cause: err}
}

func (t *Transport) retryableRequest(req *http.Request) bool {
	if !safeMethod(req) && (!t.cfg.RetryInternalServerErrors || req.Context().Value(replayRefusedKey{}) == nil) {
		return false
	}

	return req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
}

// drainAndClose consumes the body so the underlying connection can be
// returned to the keep-alive pool, then closes it. Errors are ignored —
// the caller is about to surface a different error.
func drainAndClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
	_ = resp.Body.Close()
}

// maxDrainBytes caps the drain; a larger body costs a new connection instead.
const maxDrainBytes = 64 << 10

func safeMethod(req *http.Request) bool {
	return req.Method == http.MethodGet || req.Method == http.MethodHead
}

// retryDecision returns a short non-empty reason when the response/error
// pair indicates a retryable failure, or "" when the result is final.
func (t *Transport) retryDecision(req *http.Request, resp *http.Response, err error) string {
	if !safeMethod(req) {
		// A mutation reaches this decision only when marked with
		// ReplayRefusedMutation: the caller vouched for safe replay after an
		// answered HTTP 500. Other outcomes remain terminal.
		if err == nil && resp != nil && resp.StatusCode == http.StatusInternalServerError {
			return "500 Internal Server Error"
		}

		return ""
	}

	if err != nil {
		return "transport failure"
	}

	if resp == nil {
		return ""
	}

	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		return "429 Too Many Requests"
	case http.StatusInternalServerError:
		if t.cfg.RetryInternalServerErrors {
			return "500 Internal Server Error"
		}
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return strconv.Itoa(resp.StatusCode) + " " + http.StatusText(resp.StatusCode)
	}

	return ""
}

// computeDelay picks the next sleep interval. It honours Retry-After
// (seconds form or HTTP-date form) when present and otherwise uses
// exponential backoff with full jitter.
func (t *Transport) computeDelay(attempt int, resp *http.Response) time.Duration {
	if d, ok := t.retryAfterDelay(resp); ok {
		return d
	}
	// Full jitter exponential backoff: rand within [0, 2^attempt * base].
	// Mitigates thundering-herd when many workflows retry simultaneously.
	//
	// The shift saturates instead of wrapping. Doubling a Duration is a shift
	// on an int64, and it used to be taken unguarded: with a one-second base
	// the product passes MaxInt64 at attempt 34 and comes back NEGATIVE, so
	// the cap below (a negative value is not greater than MaxDelay) left it
	// negative and rand.Int64N panicked on a non-positive bound — a crash
	// inside a retry, which is the one place a caller has asked not to fail.
	// Past attempt 62 the shift reaches zero instead, and a zero backoff is a
	// hot loop against whatever was already refusing the request.
	//
	// Neither is reachable with the retry counts this package ships, and both
	// are reachable from a Config an adopter supplies, which is why the bound
	// is enforced here rather than assumed at the call site.
	upper := t.cfg.MaxDelay
	if base := t.cfg.BaseDelay; base > 0 && attempt >= 0 && attempt < bits.LeadingZeros64(uint64(base)) {
		if shifted := base << uint(attempt); shifted < upper {
			upper = shifted
		}
	}

	if upper <= 0 {
		return 0
	}

	// nosemgrep: go.lang.security.audit.crypto.math_random.math-random-used
	// math/rand/v2 is deliberate: this is backoff jitter for retry pacing,
	// not security-sensitive randomness. crypto/rand here would burn entropy
	// for a non-cryptographic use.
	return time.Duration(rand.Uint64N(uint64(upper) + 1)) //nolint:gosec // Non-cryptographic jitter; the result is bounded by the positive duration upper.
}

// retryAfterDelay returns the server-suggested delay parsed from the
// `Retry-After` response header — either the seconds form or the
// HTTP-date form. ok=false when no usable hint is present. The delay is what
// the server asked for, uncapped; a number of seconds too large for a
// Duration is the longest Duration.
func (t *Transport) retryAfterDelay(resp *http.Response) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}

	h := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if h == "" {
		return 0, false
	}

	if strings.Trim(h, "0123456789") == "" {
		secs, err := strconv.ParseInt(h, 10, 64)
		if err != nil || secs > int64(math.MaxInt64/time.Second) {
			return math.MaxInt64, true
		}

		return time.Duration(secs) * time.Second, true
	}

	if when, err := http.ParseTime(h); err == nil {
		if d := when.Sub(t.cfg.Clock.Now()); d > 0 {
			return d, true
		}
	}

	return 0, false
}

// sleep honours context cancellation. Returns false when the context
// expires during the sleep; true when the sleep ran to completion.
func (t *Transport) sleep(ctx context.Context, d time.Duration) bool {
	timer := t.cfg.Clock.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
