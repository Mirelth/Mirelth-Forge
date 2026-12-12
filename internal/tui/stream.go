package tui

import "sync"

// streamCoalescer merges high-frequency token callbacks into one batch per
// frame. The provider can emit dozens of tokens per millisecond; forwarding each
// one as its own event forces a full-screen repaint per token and makes the
// terminal flicker. The pump goroutine drains this buffer on the frame tick and
// sends a single streamFlushMsg.
type streamCoalescer struct {
	mu      sync.Mutex
	epoch   uint64
	answer  []byte
	thought []byte
}

// PushAnswer appends one streamed answer delta.
func (c *streamCoalescer) PushAnswer(s string) {
	if s == "" {
		return
	}
	c.mu.Lock()
	c.answer = append(c.answer, s...)
	c.mu.Unlock()
}

// PushThought appends one streamed reasoning delta.
func (c *streamCoalescer) PushThought(s string) {
	if s == "" {
		return
	}
	c.mu.Lock()
	c.thought = append(c.thought, s...)
	c.mu.Unlock()
}

// Drain returns the buffered deltas in arrival order and empties the buffer,
// along with the epoch they belong to.
func (c *streamCoalescer) Drain() (answer, thought string, epoch uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	answer = string(c.answer)
	thought = string(c.thought)
	c.answer = nil
	c.thought = nil
	return answer, thought, c.epoch
}

// NewEpoch starts a new stream generation; flush messages from an older
// generation are ignored so a new turn never inherits stale preview text.
func (c *streamCoalescer) NewEpoch() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epoch++
	return c.epoch
}

// HasPending reports whether any delta is waiting to be flushed.
func (c *streamCoalescer) HasPending() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.answer) > 0 || len(c.thought) > 0
}

// frameCache suppresses repainting a frame identical to the previous one, which
// happens for spin ticks that land in the same animation phase.
type frameCache struct {
	last string
}

// Changed records frame and reports whether it differs from the previous one.
func (f *frameCache) Changed(frame string) bool {
	if frame == f.last {
		return false
	}
	f.last = frame
	return true
}

// Invalidate forces the next frame to be written even if it is unchanged.
func (f *frameCache) Invalidate() {
	f.last = ""
}
