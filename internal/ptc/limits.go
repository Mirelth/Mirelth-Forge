package ptc

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"
)

// memorySampleInterval bounds how often the watchdog inspects the Go heap.
// Memory accounting is process-wide (goja has no per-VM heap limit), so the
// limit is measured as growth over the heap baseline captured at program
// start.
const memorySampleInterval = 20 * time.Millisecond

// watchdog enforces the wall-clock and memory limits. It is the only
// goroutine allowed to call Runtime.Interrupt for those two limits; the tool
// quota interrupts from the bridge instead.
type watchdog struct {
	vm       *goja.Runtime
	lim      Limits
	baseline uint64
	stopCh   chan struct{}
	doneCh   chan struct{}
	fired    atomic.Value // *LimitError
}

func newWatchdog(vm *goja.Runtime, lim Limits) *watchdog {
	return &watchdog{
		vm:     vm,
		lim:    lim,
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
}

func (w *watchdog) start() {
	// Take the baseline after a GC so garbage from VM setup is not charged to
	// the script.
	runtime.GC()
	w.baseline = heapAlloc()
	go w.loop()
}

func heapAlloc() uint64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

func (w *watchdog) loop() {
	defer close(w.doneCh)
	tick := time.NewTicker(memorySampleInterval)
	defer tick.Stop()
	deadline := time.NewTimer(w.lim.Timeout)
	defer deadline.Stop()
	for {
		select {
		case <-w.stopCh:
			return
		case <-deadline.C:
			w.fire(&LimitError{
				Kind:   LimitTimeout,
				Detail: fmt.Sprintf("脚本执行超过墙钟上限 %s，已终止 VM", w.lim.Timeout),
			})
			return
		case <-tick.C:
			if w.lim.MaxMemoryBytes <= 0 {
				continue
			}
			used := heapAlloc()
			if used <= w.baseline {
				continue
			}
			if growth := used - w.baseline; growth > uint64(w.lim.MaxMemoryBytes) {
				w.fire(&LimitError{
					Kind:   LimitMemory,
					Detail: fmt.Sprintf("脚本内存增长超过上限 %s（当前约 %s），已终止 VM", formatBytes(w.lim.MaxMemoryBytes), formatBytes(int64(growth))),
				})
				return
			}
		}
	}
}

func (w *watchdog) fire(le *LimitError) {
	if w.fired.Load() != nil {
		return
	}
	w.fired.Store(le)
	w.vm.Interrupt(le)
}

func (w *watchdog) stop() {
	close(w.stopCh)
	<-w.doneCh
}

func (w *watchdog) limitError() *LimitError {
	if v := w.fired.Load(); v != nil {
		return v.(*LimitError)
	}
	return nil
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
