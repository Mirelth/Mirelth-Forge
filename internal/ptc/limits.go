package ptc

import (
	"context"
	"fmt"
	"runtime/metrics"
	"sync/atomic"
	"time"

	"github.com/Mirelth/Mirelth-Forge/js"
)

// memorySampleInterval bounds how often the watchdog accounts CPU time and
// inspects the Go heap.
const memorySampleInterval = 20 * time.Millisecond

// toolActivity counts in-flight tool calls. CPU budget accounting pauses while
// the VM is blocked inside a tool (approval prompt, shell command, network), so
// slow tools do not consume the script's compute budget.
type toolActivity struct {
	n atomic.Int32
}

func (a *toolActivity) enter() { a.n.Add(1) }
func (a *toolActivity) exit()  { a.n.Add(-1) }
func (a *toolActivity) busy() bool {
	return a != nil && a.n.Load() > 0
}

// watchdog enforces the wall-clock, CPU-budget and memory limits. It is the
// only goroutine allowed to call Runtime.Interrupt for those limits; the tool
// quota interrupts from the bridge instead.
//
// Memory accounting is sampled (every 20ms) and process-wide: goja has no
// per-VM heap cap, so a single huge allocation can overshoot the limit before
// the next sample and concurrent engine allocations count toward the growth.
// The CPU budget is the step-quota equivalent: a pure-computation loop is
// interrupted once it burns MaxCPUTime of executing time, which is independent
// of time spent waiting on tools.
type watchdog struct {
	vm       *goja.Runtime
	lim      Limits
	ctx      context.Context // program deadline (wall clock)
	parent   context.Context // caller context: distinguishes cancel from timeout
	activity *toolActivity
	// cpuEnforced is false when the CPU budget is not tighter than the wall
	// clock: a pure loop is then reported as a plain timeout, deterministically.
	cpuEnforced bool
	baseline    uint64
	cpuLeft     time.Duration
	stopCh      chan struct{}
	doneCh      chan struct{}
	fired       atomic.Value // *LimitError
}

func newWatchdog(vm *goja.Runtime, lim Limits, ctx, parent context.Context, activity *toolActivity) *watchdog {
	return &watchdog{
		vm:          vm,
		lim:         lim,
		ctx:         ctx,
		parent:      parent,
		activity:    activity,
		cpuEnforced: lim.MaxCPUTime > 0 && lim.MaxCPUTime < lim.Timeout,
		cpuLeft:     lim.MaxCPUTime,
		stopCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
	}
}

func (w *watchdog) start() {
	// Record the current heap as the baseline without forcing a process-wide GC
	// on every run_code call. Forced GCs serialized the whole process and
	// dominated the cost of short PTC scripts; sampling still bounds growth
	// relative to this baseline.
	w.baseline = heapAlloc()
	go w.loop()
}

func heapAlloc() uint64 {
	// runtime/metrics reads without the stop-the-world pause that
	// runtime.ReadMemStats imposes on the 20ms watchdog tick.
	samples := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(samples)
	if samples[0].Value.Kind() == metrics.KindUint64 {
		return samples[0].Value.Uint64()
	}
	return 0
}

func (w *watchdog) loop() {
	defer close(w.doneCh)
	tick := time.NewTicker(memorySampleInterval)
	defer tick.Stop()
	for {
		select {
		case <-w.stopCh:
			return
		case <-w.ctx.Done():
			w.fire(contextLimitError(w.parent, w.lim))
			return
		case <-tick.C:
			if w.cpuEnforced && !w.activity.busy() {
				w.cpuLeft -= memorySampleInterval
				if w.cpuLeft <= 0 {
					w.fire(&LimitError{
						Kind:   LimitCPU,
						Detail: fmt.Sprintf("CPU 时间片配额 %s 已耗尽，已终止 VM", w.lim.MaxCPUTime),
					})
					return
				}
			}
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
					Detail: fmt.Sprintf("脚本内存增长超过采样上限 %s（当前约 %s），已终止 VM", formatBytes(w.lim.MaxMemoryBytes), formatBytes(int64(growth))),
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
