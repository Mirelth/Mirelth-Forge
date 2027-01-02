package ptc

import (
	"context"
	"fmt"

	"github.com/Mirelth/Mirelth-Forge/js"
)

// Program installs extra sandbox globals on top of the standard tools/console
// surface. It is how domain-specific runtimes (for example browser automation
// with a page.* API) reuse the same VM, limits and watchdog without teaching
// package ptc about their domain types.
//
// Install runs once, on the Run goroutine, before the source is evaluated.
// Every global that touches the outside world must go through Host.Call so the
// operation quota, program deadline and CPU accounting apply exactly as for
// tools.* calls.
type Program interface {
	Install(vm *goja.Runtime, host *Host)
}

// Host is the bridge between a Program's globals and the runtime limits. It is
// only valid inside Install callbacks, on the Run goroutine.
type Host struct {
	vm       *goja.Runtime
	b        *bridge
	ctx      context.Context
	maxOps   int
	ops      int
	activity *toolActivity
}

func newHost(vm *goja.Runtime, b *bridge, ctx context.Context, maxOps int, activity *toolActivity) *Host {
	return &Host{vm: vm, b: b, ctx: ctx, maxOps: maxOps, activity: activity}
}

// Context is the program deadline. Programs must not create their own
// long-lived contexts from it.
func (h *Host) Context() context.Context { return h.ctx }

// Ops reports how many operations the program has performed so far.
func (h *Host) Ops() int { return h.ops }

// Call reserves one operation slot and runs fn with the program deadline while
// the VM is marked blocked (so CPU-budget accounting does not charge time spent
// in the browser). The returned error is either fn's own error (the Program
// should turn it into a catchable JS error) or a *LimitError, in which case the
// VM has already been interrupted and the global must return without throwing.
func (h *Host) Call(fn func(context.Context) (any, error)) (any, error) {
	if err := h.reserve(); err != nil {
		return nil, err
	}
	h.activity.enter()
	v, err := fn(h.ctx)
	h.activity.exit()
	if le := h.b.recordContextLimit(); le != nil {
		return nil, le
	}
	return v, err
}

// reserve claims one slot from the operation quota. Violations are
// uncatchable: the VM is interrupted instead of throwing, so a retry loop in
// script code cannot swallow the limit.
func (h *Host) reserve() error {
	if h.ctx.Err() != nil {
		return h.b.fail(h.b.ctxLimit())
	}
	if h.maxOps <= 0 {
		h.ops++
		return nil
	}
	h.ops++
	if h.ops > h.maxOps {
		return h.b.fail(&LimitError{
			Kind:   LimitOperations,
			Detail: fmt.Sprintf("浏览器操作超过配额 %d 次，已终止程序", h.maxOps),
		})
	}
	return nil
}
