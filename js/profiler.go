package goja

import (
	"errors"
	"io"
	"sync/atomic"
	"time"
)

const profInterval = 10 * time.Millisecond
const profMaxStackDepth = 64

const (
	profReqNone int32 = iota
	profReqDoSample
	profReqSampleReady
	profReqStop
)

type profiler struct{}

type _globalProfiler struct {
	p       profiler
	w       io.Writer
	enabled int32
}

var globalProfiler _globalProfiler

type profTracker struct {
	req, finished int32
	start, stop   time.Time
	numFrames     int
	frames        [profMaxStackDepth]StackFrame
}

func (p *profiler) registerVm() *profTracker {
	pt := new(profTracker)
	atomic.StoreInt32(&pt.req, profReqStop)
	return pt
}

func StartProfile(w io.Writer) error {
	return errors.New("execution profiling is not available in the slim goja build")
}

func StopProfile() {}
