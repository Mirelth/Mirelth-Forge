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
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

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
	// 400ms, 900ms, 1.9s (plus up to 250ms jitter), capped at 5s.
	base := 400 * time.Millisecond * time.Duration(1<<uint(attempt))
	if base > 5*time.Second {
		base = 5 * time.Second
	}
	jitter := time.Duration(time.Now().UnixNano()%250) * time.Millisecond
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

// doStreamRequest issues a request and retries transient failures. build is
// called once per attempt so the body can be re-read safely.
func doStreamRequest(ctx context.Context, build func() (*http.Request, error)) (*http.Response, error) {
	attempts := streamRetryAttempts()
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		req, err := build()
		if err != nil {
			return nil, err
		}
		resp, err := newStreamHTTPClient().Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			lastErr = err
			if attempt == attempts-1 || !sleepCtx(ctx, streamBackoff(attempt)) {
				return nil, err
			}
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		httpErr := &streamHTTPError{
			Status:     resp.StatusCode,
			Body:       strings.TrimSpace(string(raw)),
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		}
		lastErr = httpErr
		if !retryableStatus(resp.StatusCode) || attempt == attempts-1 {
			return nil, httpErr
		}
		wait := httpErr.RetryAfter
		if wait <= 0 {
			wait = streamBackoff(attempt)
		}
		if !sleepCtx(ctx, wait) {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

// idleBody closes the response body when no read made progress for d. It turns
// a half-open gateway connection into a normal read error instead of a hang.
type idleBody struct {
	body    io.ReadCloser
	timer   *time.Timer
	d       time.Duration
	mu      sync.Mutex
	closed  bool
	onClose func()
}

func newIdleBody(body io.ReadCloser, d time.Duration) io.ReadCloser {
	if d <= 0 {
		return body
	}
	ib := &idleBody{body: body, d: d}
	ib.timer = time.AfterFunc(d, func() {
		ib.mu.Lock()
		if !ib.closed {
			ib.closed = true
			_ = body.Close()
		}
		ib.mu.Unlock()
	})
	return ib
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 {
		b.mu.Lock()
		if !b.closed {
			b.timer.Reset(b.d)
		}
		b.mu.Unlock()
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.mu.Lock()
	b.closed = true
	b.timer.Stop()
	b.mu.Unlock()
	return b.body.Close()
}

// streamPeek is the buffered prefix produced while waiting for the first
// meaningful event of a stream.
type streamPeek struct {
	events []toolStreamEvent
	empty  bool
}

// peekStream consumes events until the first content, tool call, error or
// completion. A stream that ends without any of those is treated as empty.
func peekStream(ctx context.Context, events <-chan toolStreamEvent) (streamPeek, bool) {
	var peek streamPeek
	for {
		select {
		case <-ctx.Done():
			return peek, false
		case ev, ok := <-events:
			if !ok {
				peek.empty = true
				return peek, true
			}
			peek.events = append(peek.events, ev)
			if ev.Error != "" {
				return peek, true
			}
			if ev.Content != "" || len(ev.Calls) > 0 {
				return peek, true
			}
			if ev.Done {
				// Usage-only completion with no text and no tool call.
				peek.empty = true
				return peek, true
			}
		}
	}
}

func replayEvents(ctx context.Context, peek streamPeek, src <-chan toolStreamEvent) <-chan toolStreamEvent {
	out := make(chan toolStreamEvent, len(peek.events)+8)
	go func() {
		defer close(out)
		send := func(ev toolStreamEvent) bool {
			select {
			case out <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for _, ev := range peek.events {
			if !send(ev) {
				return
			}
		}
		for ev := range src {
			if !send(ev) {
				return
			}
		}
	}()
	return out
}

// emptyStreamError is returned when the provider answered 2xx but produced no
// content and no tool call. Retrying is safe because nothing was consumed.
var errEmptyStream = errors.New("provider stream ended without content or tool calls")

// streamWithEmptyRetry opens a stream and retries once or twice when the
// provider returns an empty 200 (a common gateway/proxy failure mode).
func streamWithEmptyRetry(ctx context.Context, open func() (<-chan toolStreamEvent, error)) (<-chan toolStreamEvent, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		events, err := open()
		if err != nil {
			// Transport/status retries already happened inside doStreamRequest.
			return nil, err
		}
		peek, ok := peekStream(ctx, events)
		if !ok {
			return nil, ctx.Err()
		}
		if !peek.empty {
			return replayEvents(ctx, peek, events), nil
		}
		lastErr = errEmptyStream
		if attempt == 0 && !sleepCtx(ctx, streamBackoff(0)) {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

// streamAbortError is sent by protocol scanners that reached EOF without a
// completion marker. Surfacing it prevents a truncated answer from being
// treated as a successful empty turn.
func streamAbortError(reason string) toolStreamEvent {
	return toolStreamEvent{Error: "provider stream truncated: " + reason}
}

// errorChunkStream surfaces a stream failure as an error chunk. Synth treats a
// top-level Stream error as "try the non-streaming CallTools path", which would
// double every failure; an in-band error stops the turn with one clear message.
func errorChunkStream(err error) <-chan synth.Chunk {
	ch := make(chan synth.Chunk, 1)
	if err != nil {
		ch <- synth.Chunk{Error: err.Error()}
	}
	close(ch)
	return ch
}
