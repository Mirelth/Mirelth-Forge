package config

// Shared HTTP transport for the single-request tool streaming path.
//
// The streaming clients intentionally bypass synth.ResilientProvider (it cannot
// carry tool-call deltas), so this file provides the pieces that wrapper would
// otherwise give us: bounded connection setup, an idle-read watchdog, retries
// with Retry-After/backoff for retryable statuses and transport errors, and
// detection of empty/truncated streams.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type liveStreamCtxKey struct{}

// WithLiveStream controls whether SSE streams emit tokens immediately as they
// arrive (true for interactive frontends) or buffer until the completion marker
// (false for headless/eval mid-stream retry safety). FORGE_STREAM_LIVE overrides
// the context value.
func WithLiveStream(ctx context.Context, enabled bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, liveStreamCtxKey{}, enabled)
}

// LiveStreamFromContext returns the context live-stream preference, if set.
func LiveStreamFromContext(ctx context.Context) (bool, bool) {
	if ctx == nil {
		return false, false
	}
	v, ok := ctx.Value(liveStreamCtxKey{}).(bool)
	return v, ok
}

func useLiveStream(ctx context.Context) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_STREAM_LIVE"))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	if v, ok := LiveStreamFromContext(ctx); ok {
		return v
	}
	return false
}

// streamHTTPError carries the status code so retries can tell transient
// provider failures (429/5xx) from permanent ones (400/401/403/404).
type streamHTTPError struct {
	Status     int
	Body       string
	RetryAfter time.Duration
}

func (e *streamHTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("provider stream HTTP %d", e.Status)
	}
	return fmt.Sprintf("provider stream HTTP %d: %s", e.Status, e.Body)
}

func streamRetryAttempts() int {
	raw := strings.TrimSpace(os.Getenv("FORGE_STREAM_RETRIES"))
	if raw == "" {
		return 3
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 3
	}
	if n > 5 {
		n = 5
	}
	return n
}

func streamIdleTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("FORGE_STREAM_IDLE_TIMEOUT"))
	if raw == "" {
		return 300 * time.Second
	}
	sec, err := strconv.Atoi(raw)
	if err != nil || sec < 1 {
		return 300 * time.Second
	}
	return time.Duration(sec) * time.Second
}

const maxStreamRetryAfter = 60 * time.Second

func retryableStatus(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout, 529:
		return true
	}
	return false
}

// parseRetryAfter understands both delta-seconds and HTTP-date forms.
func parseRetryAfter(raw string) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if sec, err := strconv.Atoi(raw); err == nil && sec >= 0 {
		return time.Duration(sec) * time.Second
	}
	if when, err := http.ParseTime(raw); err == nil {
		if d := time.Until(when); d > 0 {
			return d
		}
	}
	return 0
}

func streamBackoff(attempt int) time.Duration {
	// 400ms, 800ms, 1.6s ... capped at 5s, plus up to 250ms of random jitter.
	if attempt < 0 {
		attempt = 0
	}
	shift := uint(attempt)
	if shift > 4 {
		shift = 4
	}
	base := 400 * time.Millisecond * time.Duration(1<<shift)
	if base > 5*time.Second {
		base = 5 * time.Second
	}
	jitter := time.Duration(rand.Int64N(250)) * time.Millisecond
	return base + jitter
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

var defaultStreamHTTPClient = newStreamHTTPClient()

func newStreamHTTPClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 180 * time.Second,
			ExpectContinueTimeout: time.Second,
		},
	}
}

// cancelBody ties a response body to its attempt context. Closing the body
// cancels the attempt, and an idle timeout can cancel the attempt directly so
// the transport aborts a read that is parked on a half-open connection.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	// Cancel first: it is guaranteed to unblock a read parked in the transport,
	// while closing a body can wait on that read.
	b.cancel()
	return b.ReadCloser.Close()
}

// streamBudget tracks the provider requests issued during one streaming turn.
// Connection/status retries and mid-stream retries draw from the same
// FORGE_STREAM_RETRIES budget so total requests never exceed it.
type streamBudget struct {
	mu      sync.Mutex
	max     int
	attempt int
}

func newStreamBudget(limit int) *streamBudget {
	if limit < 1 {
		limit = 1
	}
	return &streamBudget{max: limit}
}

func (b *streamBudget) take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.attempt >= b.max {
		return false
	}
	b.attempt++
	return true
}

func (b *streamBudget) remaining() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.attempt < b.max
}

var errStreamBudgetExhausted = errors.New("provider stream retry budget exhausted")

// doStreamRequest issues a request and retries transient failures. build is
// called once per attempt so the body can be re-read safely. Each attempt gets
// its own context so a watchdog firing on one response cannot tear down a
// later retry. Attempts are drawn from budget when provided so connection
// retries share one budget with mid-stream retries.
func doStreamRequest(ctx context.Context, build func() (*http.Request, error), budget *streamBudget) (*http.Response, error) {
	if budget == nil {
		budget = newStreamBudget(streamRetryAttempts())
	}
	var lastErr error
	backoff := 0
	tel := StreamTelemetryFromContext(ctx)
	for budget.take() {
		tel.addAttempt()
		attemptCtx, cancel := context.WithCancel(ctx)
		req, err := build()
		if err != nil {
			cancel()
			return nil, err
		}
		req = req.WithContext(attemptCtx)
		resp, err := defaultStreamHTTPClient.Do(req)
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return nil, err
			}
			lastErr = err
			if !budget.remaining() {
				return nil, err
			}
			wait := streamBackoff(backoff)
			tel.recordRetry(0, wait)
			if !sleepCtx(ctx, wait) {
				return nil, err
			}
			backoff++
			continue
		}
		tel.recordHTTPStatus(resp.StatusCode)
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			for _, h := range []string{"x-request-id", "request-id", "x-amzn-requestid", "anthropic-request-id", "openai-request-id"} {
				if id := strings.TrimSpace(resp.Header.Get(h)); id != "" {
					tel.recordRequestID(id)
					break
				}
			}
			resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
			return resp, nil
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		cancel()
		httpErr := &streamHTTPError{
			Status:     resp.StatusCode,
			Body:       strings.TrimSpace(string(raw)),
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		}
		lastErr = httpErr
		if !retryableStatus(resp.StatusCode) || permanentStreamErrorText(httpErr.Body) || httpErr.RetryAfter > maxStreamRetryAfter || !budget.remaining() {
			return nil, httpErr
		}
		wait := httpErr.RetryAfter
		if wait <= 0 {
			wait = streamBackoff(backoff)
		}
		tel.recordRetry(resp.StatusCode, wait)
		if !sleepCtx(ctx, wait) {
			return nil, lastErr
		}
		backoff++
	}
	if lastErr == nil {
		lastErr = errStreamBudgetExhausted
	}
	return nil, lastErr
}

// errStreamIdle is surfaced when the peer stops sending data for longer than
// the idle watchdog window. It is terminal for the response: the watchdog
// abandons the blocked read instead of waiting for the transport to notice a
// half-open connection. A new stream attempt would simply wait through the
// whole watchdog window again, so idle timeouts are not retried; they may
// still use the non-streaming fallback.
var errStreamIdle = errors.New("provider stream idle timeout")

// isIdleStreamError recognises the idle watchdog error even after it has been
// wrapped by a protocol scanner or provider.
func isIdleStreamError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errStreamIdle) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "idle timeout")
}

// errStreamClosed is returned by a read that happens after the body was closed.
var errStreamClosed = errors.New("provider stream body closed")

// idleBody enforces an idle-read deadline on a response body. The underlying
// read runs on a helper goroutine and the timer is armed per read, so the
// deadline is reported immediately even when the ReadCloser does not interrupt
// a blocked Read on Close (a half-open gateway can keep a read parked
// indefinitely). When the body carries an attempt context, the timeout cancels
// it so the transport tears the connection down and the abandoned read does
// not linger.
type idleBody struct {
	body   io.ReadCloser
	d      time.Duration
	cancel context.CancelFunc

	mu        sync.Mutex
	err       error
	closed    bool
	closeOnce sync.Once

	startOnce  sync.Once
	stopOnce   sync.Once
	reqCh      chan struct{}
	resCh      chan idleReadResult
	ackCh      chan struct{}
	stopCh     chan struct{}
	pending    []byte
	pendingErr error
}

func (b *idleBody) closeStop() {
	b.stopOnce.Do(func() { close(b.stopCh) })
}

func newIdleBody(body io.ReadCloser, d time.Duration) io.ReadCloser {
	if d <= 0 {
		return body
	}
	ib := &idleBody{
		body:   body,
		d:      d,
		reqCh:  make(chan struct{}),
		resCh:  make(chan idleReadResult),
		ackCh:  make(chan struct{}),
		stopCh: make(chan struct{}),
	}
	if cb, ok := body.(*cancelBody); ok {
		ib.cancel = cb.cancel
	}
	return ib
}

// idleReadBufferSize is the fixed scratch buffer used by the single reader
// goroutine that backs every idleBody. It matches io.Copy's default buffer and
// sits below the scanners' 64 KiB initial buffers, so a Read practically never
// has to hand back leftover bytes.
const idleReadBufferSize = 32 * 1024

type idleReadResult struct {
	data []byte
	n    int
	err  error
}

// startReader launches the one reader goroutine owned by this body. It reads
// into a single fixed buffer and hands the result to Read, waiting for an ack
// before reusing the buffer. Replacing the old per-Read goroutine + per-Read
// len(p) buffer allocation removes both the goroutine churn and the large
// transient allocations on every scanner refill.
func (b *idleBody) startReader() {
	b.startOnce.Do(func() {
		go func() {
			buf := make([]byte, idleReadBufferSize)
			for {
				select {
				case <-b.reqCh:
				case <-b.stopCh:
					return
				}
				n, err := b.body.Read(buf)
				select {
				case b.resCh <- idleReadResult{data: buf, n: n, err: err}:
				case <-b.stopCh:
					return
				}
				select {
				case <-b.ackCh:
				case <-b.stopCh:
					return
				}
				if err != nil {
					b.mu.Lock()
					if b.err == nil {
						b.err = err
					}
					b.mu.Unlock()
					b.closeStop()
					return
				}
			}
		}()
	})
}

func (b *idleBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	terminal := b.err
	pending := b.pending
	pendingErr := b.pendingErr
	if len(pending) > 0 {
		n := copy(p, pending)
		b.pending = b.pending[n:]
		if len(b.pending) == 0 && pendingErr != nil {
			b.pendingErr = nil
			if b.err == nil {
				b.err = pendingErr
			}
			b.mu.Unlock()
			return n, pendingErr
		}
		b.mu.Unlock()
		return n, nil
	}
	b.mu.Unlock()
	if terminal != nil {
		return 0, terminal
	}
	if len(p) == 0 {
		return 0, nil
	}

	b.startReader()
	select {
	case b.reqCh <- struct{}{}:
	case <-b.stopCh:
		b.mu.Lock()
		err := b.err
		b.mu.Unlock()
		if err != nil {
			return 0, err
		}
		return 0, errStreamClosed
	}

	timer := time.NewTimer(b.d)
	defer timer.Stop()
	select {
	case r := <-b.resCh:
		n := copy(p, r.data[:r.n])
		if n < r.n {
			leftover := make([]byte, r.n-n)
			copy(leftover, r.data[n:r.n])
			b.mu.Lock()
			b.pending = leftover
			b.pendingErr = r.err
			b.mu.Unlock()
			select {
			case b.ackCh <- struct{}{}:
			case <-b.stopCh:
			}
			return n, nil
		}
		if r.err != nil {
			b.mu.Lock()
			if b.err == nil {
				b.err = r.err
			}
			b.mu.Unlock()
		}
		// Release the shared buffer before returning; the reader waits for
		// this ack before it can touch the buffer again.
		select {
		case b.ackCh <- struct{}{}:
		case <-b.stopCh:
		}
		return n, r.err
	case <-timer.C:
		b.expire()
		return 0, errStreamIdle
	}
}

// expire records the timeout once and unblocks the transport. Closing a body
// can itself block while a read is parked, so it only ever happens on a helper
// goroutine: the caller's Read must return without waiting for the peer.
func (b *idleBody) expire() {
	b.mu.Lock()
	if b.err != nil {
		b.mu.Unlock()
		return
	}
	b.err = errStreamIdle
	cancel := b.cancel
	b.mu.Unlock()

	if cancel != nil {
		cancel()
		return
	}
	go func() { _ = b.closeBody() }()
}

// closeBody closes the underlying body exactly once; an explicit Close racing
// a watchdog timeout never closes the peer twice. Callers that did not run the
// close observe a nil error, which every current caller discards.
func (b *idleBody) closeBody() error {
	var err error
	b.closeOnce.Do(func() { err = b.body.Close() })
	return err
}

func (b *idleBody) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	if b.err == nil {
		b.err = errStreamClosed
	}
	cancel := b.cancel
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	// Wake a reader goroutine waiting on the request/result handshake.
	b.closeStop()
	return b.closeBody()
}

// permanentStreamError marks a failure that retrying or falling back to a
// non-streaming request cannot fix (e.g. an in-stream invalid_request_error).
type permanentStreamError struct {
	err error
}

func (e *permanentStreamError) Error() string { return e.err.Error() }
func (e *permanentStreamError) Unwrap() error { return e.err }

// permanentStreamErrorText recognises provider errors that describe a
// deterministic request/configuration problem rather than a transient outage.
func permanentStreamErrorText(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return false
	}
	for _, marker := range []string{
		"http 400", "http 401", "http 403", "http 404", "http 422",
		"invalid_request", "invalid request", "invalid_argument", "invalid argument",
		"authentication", "unauthenticated", "unauthorized",
		"permission", "forbidden", "not_found", "not found",
		"request_too_large", "context_length", "context length", "maximum context",
		"too many tokens", "invalid api key", "invalid x-api-key", "api key not valid", "x-api-key",
		"insufficient_quota", "insufficient quota", "billing",
		"weekly_credit_limit", "monthly_credit_limit", "daily_credit_limit",
		"used 100% of your", "credit balance is too low", "exceeded your current quota",
		"content_policy", "content policy", "safety",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// streamErrorFallbackAllowed reports whether a failed streaming attempt should
// be retried with a non-streaming Complete/CallTools request. Cancellation and
// permanent client errors are surfaced as-is.
func streamErrorFallbackAllowed(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var perm *permanentStreamError
	if errors.As(err, &perm) {
		return false
	}
	var httpErr *streamHTTPError
	if errors.As(err, &httpErr) {
		if permanentStreamErrorText(httpErr.Body) || httpErr.RetryAfter > maxStreamRetryAfter {
			return false
		}
		return retryableStatus(httpErr.Status)
	}
	return !permanentStreamErrorText(err.Error())
}

// streamAbortError is sent by protocol scanners that reached EOF without a
// completion marker. Surfacing it prevents a truncated answer from being
// treated as a successful empty turn.
func streamAbortError(reason string) toolStreamEvent {
	return toolStreamEvent{Error: "provider stream truncated: " + reason}
}

// errorChunkStream surfaces a stream failure after the wrapper's retry and
// non-streaming fallback budget is exhausted. Synth treats a top-level Stream
// error as an invitation to call CallTools, which would double every failure;
// an in-band chunk stops the turn with one clear message.
func errorChunkStream(err error) <-chan synth.Chunk {
	ch := make(chan synth.Chunk, 1)
	if err != nil {
		ch <- synth.Chunk{Error: err.Error()}
	}
	close(ch)
	return ch
}

// errStreamTruncated marks an EOF that arrived before the protocol completion
// marker. It is retryable because the peer may have dropped the connection.
var errStreamTruncated = errors.New("provider stream truncated")

// emptyStreamError is returned when the provider answered 2xx but produced no
// content and no tool call. Retrying is safe because nothing was consumed.
var errEmptyStream = errors.New("provider stream ended without content or tool calls")

type streamFailure struct {
	err       error
	retryable bool
	permanent bool
}

func (f *streamFailure) Error() string { return f.err.Error() }
func (f *streamFailure) Unwrap() error { return f.err }

// readStreamAttempt buffers a complete stream attempt. Mid-stream error events,
// connection resets and truncated EOFs discard the buffered events so a retry
// cannot duplicate partial content, and in-band errors are classified as
// retryable or permanent.
func readStreamAttempt(ctx context.Context, events <-chan toolStreamEvent) ([]toolStreamEvent, error) {
	var buffered []toolStreamEvent
	hasData := false
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case ev, ok := <-events:
			if !ok {
				if hasData {
					return nil, &streamFailure{err: fmt.Errorf("%w: missing completion marker", errStreamTruncated), retryable: true}
				}
				return nil, &streamFailure{err: errEmptyStream, retryable: true}
			}
			if ev.Error != "" {
				err := errors.New(ev.Error)
				permanent := ev.Permanent || permanentStreamErrorText(ev.Error)
				retryable := !permanent && !isIdleStreamError(err)
				return nil, &streamFailure{err: err, retryable: retryable, permanent: permanent}
			}
			if toolStreamEventHasData(ev) {
				hasData = true
			}
			buffered = append(buffered, ev)
			if ev.Done {
				if !hasData {
					return nil, &streamFailure{err: errEmptyStream, retryable: true}
				}
				return buffered, nil
			}
		}
	}
}

// streamWithRetry opens a protocol event stream and retries after a mid-stream
// failure (error event, truncated EOF, connection reset) using the same
// FORGE_STREAM_RETRIES budget and exponential backoff+jitter as connection
// setup. The open callback receives the shared budget and passes it to
// doStreamRequest, so connection/status retries and mid-stream retries never
// issue more than FORGE_STREAM_RETRIES requests in total. An error returned
// from open() is returned directly because doStreamRequest has already spent
// the relevant attempts (or the failure is permanent).
func streamWithRetry(ctx context.Context, open func(*streamBudget) (<-chan toolStreamEvent, error)) ([]toolStreamEvent, error) {
	budget := newStreamBudget(streamRetryAttempts())
	var lastErr error
	backoff := 0
	for budget.remaining() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		events, err := open(budget)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		buffered, rerr := readStreamAttempt(ctx, events)
		if rerr == nil {
			return buffered, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var failure *streamFailure
		if !errors.As(rerr, &failure) {
			return nil, rerr
		}
		lastErr = failure.err
		if !failure.retryable {
			if failure.permanent {
				return nil, &permanentStreamError{err: failure.err}
			}
			return nil, failure.err
		}
		if !budget.remaining() {
			break
		}
		wait := streamBackoff(backoff)
		StreamTelemetryFromContext(ctx).recordRetry(0, wait)
		if !sleepCtx(ctx, wait) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			break
		}
		backoff++
	}
	if lastErr == nil {
		lastErr = errEmptyStream
	}
	return nil, lastErr
}

// readSynthAttempt buffers one provider-level stream attempt so a mid-stream
// error chunk or a truncated stream (channel closed after content without a
// Done chunk) can be retried without replaying partial tokens.
func readSynthAttempt(ctx context.Context, src <-chan synth.Chunk) ([]synth.Chunk, error) {
	var buffered []synth.Chunk
	hasData := false
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case c, ok := <-src:
			if !ok {
				if hasData {
					return nil, &streamFailure{err: fmt.Errorf("%w: missing completion marker", errStreamTruncated), retryable: true}
				}
				return nil, &streamFailure{err: errEmptyStream, retryable: true}
			}
			if c.Error != "" {
				err := errors.New(c.Error)
				permanent := permanentStreamErrorText(c.Error)
				retryable := !permanent && !isIdleStreamError(err)
				return nil, &streamFailure{err: err, retryable: retryable, permanent: permanent}
			}
			if c.Content != "" {
				hasData = true
			}
			buffered = append(buffered, c)
			if c.Done {
				if !hasData {
					return nil, &streamFailure{err: errEmptyStream, retryable: true}
				}
				return buffered, nil
			}
		}
	}
}

// retrySynthStream applies the FORGE_STREAM_RETRIES budget to the
// provider-level Stream used when tool streaming is disabled or no tools are
// advertised. Both Stream-open failures and mid-stream failures consume the
// same budget with exponential backoff+jitter; permanent errors stop
// immediately and idle timeouts are not retried (but remain eligible for the
// non-streaming fallback).
func retrySynthStream(ctx context.Context, open func() (<-chan synth.Chunk, error)) ([]synth.Chunk, error) {
	attempts := streamRetryAttempts()
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		src, err := open()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var perm *permanentStreamError
			if errors.As(err, &perm) {
				return nil, perm
			}
			var httpErr *streamHTTPError
			if errors.As(err, &httpErr) && !retryableStatus(httpErr.Status) {
				return nil, &permanentStreamError{err: err}
			}
			if permanentStreamErrorText(err.Error()) {
				return nil, &permanentStreamError{err: err}
			}
			if isIdleStreamError(err) {
				return nil, err
			}
			// ResilientProvider.Stream already retried its primary and returns
			// ErrFallbackFailed (losing the typed error); retrying it here would
			// stack two budgets and multiply provider load. Circuit-open errors
			// are likewise already decided by the inner wrapper.
			if errors.Is(err, synth.ErrFallbackFailed) || errors.Is(err, synth.ErrCircuitOpen) {
				return nil, err
			}
			lastErr = err
			if attempt == attempts-1 {
				break
			}
			if !sleepCtx(ctx, streamBackoff(attempt)) {
				if cerr := ctx.Err(); cerr != nil {
					return nil, cerr
				}
				break
			}
			continue
		}
		buffered, rerr := readSynthAttempt(ctx, src)
		if rerr == nil {
			return buffered, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var failure *streamFailure
		if !errors.As(rerr, &failure) {
			return nil, rerr
		}
		lastErr = failure.err
		if !failure.retryable {
			if failure.permanent {
				return nil, &permanentStreamError{err: failure.err}
			}
			return nil, failure.err
		}
		if attempt == attempts-1 {
			break
		}
		if !sleepCtx(ctx, streamBackoff(attempt)) {
			if cerr := ctx.Err(); cerr != nil {
				return nil, cerr
			}
			break
		}
	}
	if lastErr == nil {
		lastErr = errEmptyStream
	}
	return nil, lastErr
}

// retrySynthComplete applies the FORGE_STREAM_RETRIES budget to a non-streaming
// completion used as the delegated stream path for protocols without a Forge
// SSE/NDJSON parser. A buffered HTTP response cannot be silently truncated the
// way Synth's stream providers collapse scanner errors into Chunk{Done:true};
// transient transport, HTTP or response-parse failures are retried with the
// same backoff+jitter, an empty 200 response is treated like an empty stream,
// and permanent errors stop immediately.
func retrySynthComplete(ctx context.Context, complete func() (*synth.CompletionResponse, error)) (*synth.CompletionResponse, error) {
	attempts := streamRetryAttempts()
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resp, err := complete()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			var perm *permanentStreamError
			if errors.As(err, &perm) {
				return nil, perm
			}
			if permanentStreamErrorText(err.Error()) {
				return nil, &permanentStreamError{err: err}
			}
			if isIdleStreamError(err) {
				return nil, err
			}
			if errors.Is(err, synth.ErrFallbackFailed) || errors.Is(err, synth.ErrCircuitOpen) || errors.Is(err, synth.ErrRetriesExhausted) {
				return nil, err
			}
			lastErr = err
		} else if resp == nil || resp.Content == "" {
			// A 200 with no content carries nothing to replay; treat it like an
			// empty stream so it is retried and can fall back to CallTools.
			lastErr = errEmptyStream
		} else {
			return resp, nil
		}
		if attempt == attempts-1 || !sleepCtx(ctx, streamBackoff(attempt)) {
			if cerr := ctx.Err(); cerr != nil {
				return nil, cerr
			}
			break
		}
	}
	if lastErr == nil {
		lastErr = errEmptyStream
	}
	return nil, lastErr
}
