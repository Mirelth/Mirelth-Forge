package tui

import (
	"strings"
	"sync"
	"testing"
)

func TestStreamCoalescerMergesInOrder(t *testing.T) {
	var c streamCoalescer
	c.PushAnswer("he")
	c.PushAnswer("llo")
	c.PushThought("think")
	c.PushThought("ing")
	if !c.HasPending() {
		t.Fatal("coalescer must report pending deltas")
	}
	answer, thought, epoch := c.Drain()
	if answer != "hello" || thought != "thinking" {
		t.Fatalf("unexpected drain: answer=%q thought=%q", answer, thought)
	}
	if epoch != 0 {
		t.Fatalf("fresh coalescer must be epoch 0, got %d", epoch)
	}
	if c.HasPending() {
		t.Fatal("drain must empty the buffer")
	}
	againA, againT, _ := c.Drain()
	if againA != "" || againT != "" {
		t.Fatalf("second drain must be empty, got %q %q", againA, againT)
	}
	if got := c.NewEpoch(); got != 1 {
		t.Fatalf("first new epoch must be 1, got %d", got)
	}
	c.PushAnswer("next")
	_, _, nextEpoch := c.Drain()
	if nextEpoch != 1 {
		t.Fatalf("flushed tokens must carry the new epoch, got %d", nextEpoch)
	}
}

func TestStreamCoalescerConcurrentPushes(t *testing.T) {
	var c streamCoalescer
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				c.PushAnswer("ab")
			}
		}()
	}
	wg.Wait()
	answer, _, _ := c.Drain()
	if len(answer) != 8*100*2 {
		t.Fatalf("concurrent pushes lost data: got %d bytes", len(answer))
	}
	if strings.Trim(answer, "ab") != "" {
		t.Fatalf("unexpected answer content: %q", answer)
	}
}

func TestFrameCacheSkipsIdenticalFrames(t *testing.T) {
	var f frameCache
	if !f.Changed("frame-1") {
		t.Fatal("first frame must be written")
	}
	if f.Changed("frame-1") {
		t.Fatal("identical frame must be suppressed")
	}
	if !f.Changed("frame-2") {
		t.Fatal("changed frame must be written")
	}
	f.Invalidate()
	if !f.Changed("frame-2") {
		t.Fatal("invalidated cache must write an identical frame")
	}
}

func TestParseKeysCtrlO(t *testing.T) {
	evs, rem := ParseKeys([]byte{0x0f})
	if len(rem) != 0 || len(evs) != 1 || evs[0].Kind != KeyCtrlO {
		t.Fatalf("expected Ctrl+O, got %+v rem=%v", evs, rem)
	}
}
