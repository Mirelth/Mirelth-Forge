package computeruse

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/png" // register PNG decoder for pixel diffs
	"os"
	"sync"
	"time"
)

const (
	// DefaultSettleTimeout bounds computer.waitSettle by default.
	DefaultSettleTimeout = 3 * time.Second
	// MaxSettleTimeout caps the configurable settle wait.
	MaxSettleTimeout = 15 * time.Second
	// DefaultSettleInterval is the pause between settle polls.
	DefaultSettleInterval = 120 * time.Millisecond
	minSettleInterval     = 40 * time.Millisecond
	maxSettleInterval     = time.Second
	defaultStableFrames   = 2
	maxStableFrames       = 10
)

// ChangeResult reports the visual difference between two screenshots. It
// carries both content hashes (fast equality) and a pixel-level ratio so a
// single changed timestamp or caret cannot be mistaken for a meaningful update
// when a threshold is supplied.
type ChangeResult struct {
	BeforeSHA256        string  `json:"before_sha256"`
	AfterSHA256         string  `json:"after_sha256"`
	Width               int     `json:"width"`
	Height              int     `json:"height"`
	TotalPixels         int     `json:"total_pixels"`
	ChangedPixels       int     `json:"changed_pixels"`
	ChangedRatio        float64 `json:"changed_ratio"`
	SizeChanged         bool    `json:"size_changed,omitempty"`
	Changed             bool    `json:"changed"`
	BaselineInitialized bool    `json:"baseline_initialized,omitempty"`
}

// Map converts a ChangeResult into the lower-case map handed to goja scripts.
func (r ChangeResult) Map() map[string]any {
	m := map[string]any{
		"before_sha256":  r.BeforeSHA256,
		"after_sha256":   r.AfterSHA256,
		"width":          r.Width,
		"height":         r.Height,
		"total_pixels":   r.TotalPixels,
		"changed_pixels": r.ChangedPixels,
		"changed_ratio":  r.ChangedRatio,
		"changed":        r.Changed,
	}
	if r.SizeChanged {
		m["size_changed"] = true
	}
	if r.BaselineInitialized {
		m["baseline_initialized"] = true
	}
	return m
}

// ImageSHA256 returns the lowercase hex SHA-256 digest of raw PNG bytes.
func ImageSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ComparePNG compares two PNG screenshots and reports changed pixels. changed
// is true when the pixel ratio is strictly greater than threshold (a zero
// threshold therefore flags any differing pixel).
func ComparePNG(before, after []byte, threshold float64) (ChangeResult, error) {
	res := ChangeResult{
		BeforeSHA256: ImageSHA256(before),
		AfterSHA256:  ImageSHA256(after),
	}
	if threshold < 0 {
		threshold = 0
	}
	if res.BeforeSHA256 == res.AfterSHA256 {
		if img, err := decodePNG(before); err == nil {
			b := img.Bounds()
			res.Width, res.Height = b.Dx(), b.Dy()
			res.TotalPixels = b.Dx() * b.Dy()
		}
		return res, nil
	}
	bimg, err := decodePNG(before)
	if err != nil {
		return res, fmt.Errorf("解码基准截图失败：%w", err)
	}
	aimg, err := decodePNG(after)
	if err != nil {
		return res, fmt.Errorf("解码当前截图失败：%w", err)
	}
	bb, ab := bimg.Bounds(), aimg.Bounds()
	res.Width, res.Height = ab.Dx(), ab.Dy()
	if bb.Dx() != ab.Dx() || bb.Dy() != ab.Dy() {
		res.SizeChanged = true
		res.Changed = true
		res.TotalPixels = ab.Dx() * ab.Dy()
		res.ChangedPixels = res.TotalPixels
		res.ChangedRatio = 1
		return res, nil
	}
	total := bb.Dx() * bb.Dy()
	res.TotalPixels = total
	if total == 0 {
		return res, nil
	}
	changed := 0
	for y := 0; y < bb.Dy(); y++ {
		for x := 0; x < bb.Dx(); x++ {
			r1, g1, b1, a1 := bimg.At(bb.Min.X+x, bb.Min.Y+y).RGBA()
			r2, g2, b2, a2 := aimg.At(ab.Min.X+x, ab.Min.Y+y).RGBA()
			if r1 != r2 || g1 != g2 || b1 != b2 || a1 != a2 {
				changed++
			}
		}
	}
	res.ChangedPixels = changed
	res.ChangedRatio = float64(changed) / float64(total)
	if threshold <= 0 {
		res.Changed = changed > 0
	} else {
		res.Changed = res.ChangedRatio > threshold
	}
	return res, nil
}

func decodePNG(data []byte) (image.Image, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
}

// ChangeTracker keeps a baseline screenshot so a program (or computer_act) can
// compare each new frame against what it last observed.
type ChangeTracker struct {
	mu       sync.Mutex
	baseline []byte
	hash     string
}

// NewChangeTracker returns an empty tracker; the first ComparePNG initializes it.
func NewChangeTracker() *ChangeTracker { return &ChangeTracker{} }

// HasBaseline reports whether a baseline frame has been stored.
func (t *ChangeTracker) HasBaseline() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.baseline != nil
}

// BaselineSHA256 returns the stored baseline hash (empty when unset).
func (t *ChangeTracker) BaselineSHA256() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.hash
}

// BaselinePNG returns a copy of the stored baseline bytes.
func (t *ChangeTracker) BaselinePNG() []byte {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.baseline == nil {
		return nil
	}
	return append([]byte(nil), t.baseline...)
}

// SetBaseline stores png as the new reference frame.
func (t *ChangeTracker) SetBaseline(png []byte) {
	if t == nil || len(png) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.baseline = append([]byte(nil), png...)
	t.hash = ImageSHA256(png)
}

// ComparePNG compares png against the stored baseline. When no baseline exists
// it is initialized from png and the result reports BaselineInitialized with
// Changed=false.
func (t *ChangeTracker) ComparePNG(png []byte, threshold float64) (ChangeResult, error) {
	if t == nil {
		return ChangeResult{}, fmt.Errorf("change tracker 为空")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.baseline == nil {
		t.baseline = append([]byte(nil), png...)
		t.hash = ImageSHA256(png)
		res := ChangeResult{
			BeforeSHA256:        t.hash,
			AfterSHA256:         t.hash,
			Changed:             false,
			BaselineInitialized: true,
		}
		if img, err := decodePNG(png); err == nil {
			b := img.Bounds()
			res.Width, res.Height = b.Dx(), b.Dy()
			res.TotalPixels = b.Dx() * b.Dy()
		}
		return res, nil
	}
	return ComparePNG(t.baseline, png, threshold)
}

// CapturePNG captures the screen (or region) and returns its raw PNG bytes.
func (s *Session) CapturePNG(ctx context.Context, region *Rect) ([]byte, *Screenshot, error) {
	shot, err := s.Screenshot(ctx, region)
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(shot.Path)
	if err != nil {
		return nil, shot, fmt.Errorf("读取截图失败：%w", err)
	}
	return data, shot, nil
}

// SettleOptions configures WaitSettle.
type SettleOptions struct {
	Timeout      time.Duration
	Interval     time.Duration
	Threshold    float64
	StableFrames int
}

// SettleResult describes a settled screen wait.
type SettleResult struct {
	Polls     int           `json:"polls"`
	Elapsed   time.Duration `json:"elapsed"`
	Width     int           `json:"width"`
	Height    int           `json:"height"`
	SHA256    string        `json:"sha256"`
	Stable    int           `json:"stable_frames"`
	LastRatio float64       `json:"last_changed_ratio"`
}

// WaitSettle polls the screen until consecutive frames stop changing, either
// pixel-for-pixel or within opts.Threshold, for opts.StableFrames comparisons.
// It returns the settled frame's PNG bytes and screenshot metadata.
func (s *Session) WaitSettle(ctx context.Context, region *Rect, opts SettleOptions) (*SettleResult, []byte, *Screenshot, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultSettleTimeout
	}
	if opts.Timeout > MaxSettleTimeout {
		opts.Timeout = MaxSettleTimeout
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultSettleInterval
	}
	if opts.Interval < minSettleInterval {
		opts.Interval = minSettleInterval
	}
	if opts.Interval > maxSettleInterval {
		opts.Interval = maxSettleInterval
	}
	if opts.Threshold < 0 {
		opts.Threshold = 0
	}
	if opts.StableFrames <= 0 {
		opts.StableFrames = defaultStableFrames
	}
	if opts.StableFrames > maxStableFrames {
		opts.StableFrames = maxStableFrames
	}
	start := time.Now()
	deadline := start.Add(opts.Timeout)
	var prev []byte
	stable := 0
	polls := 0
	lastRatio := 0.0
	for {
		data, shot, err := s.CapturePNG(ctx, region)
		if err != nil {
			return nil, nil, nil, err
		}
		polls++
		if prev != nil {
			cmp, cerr := ComparePNG(prev, data, opts.Threshold)
			if cerr != nil {
				return nil, nil, nil, cerr
			}
			lastRatio = cmp.ChangedRatio
			if cmp.Changed {
				stable = 0
			} else {
				stable++
			}
			if stable >= opts.StableFrames {
				res := &SettleResult{
					Polls:     polls,
					Elapsed:   time.Since(start),
					Width:     shot.Width,
					Height:    shot.Height,
					SHA256:    cmp.AfterSHA256,
					Stable:    stable,
					LastRatio: lastRatio,
				}
				return res, data, shot, nil
			}
		}
		if time.Now().After(deadline) {
			return nil, nil, nil, fmt.Errorf("画面在 %s 内仍在变化（已轮询 %d 次，最后变化比例 %.4f）；可增大 timeout_ms 或 threshold",
				opts.Timeout, polls, lastRatio)
		}
		prev = data
		if err := sleepCtx(ctx, opts.Interval); err != nil {
			return nil, nil, nil, err
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
