package computeruse

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
)

func encodeSolidPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func encodeWithPixel(t *testing.T, w, h int, base color.RGBA, px, py int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, base)
		}
	}
	img.SetRGBA(px, py, c)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

type scriptedCaptureBackend struct {
	*fakeBackend
	mu      sync.Mutex
	frames  [][]byte
	gen     func(i int) []byte
	idx     int
	regions []*Rect
}

func (b *scriptedCaptureBackend) Capture(ctx context.Context, path string, region *Rect) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if region != nil {
		cp := *region
		b.regions = append(b.regions, &cp)
	} else {
		b.regions = append(b.regions, nil)
	}
	var data []byte
	switch {
	case b.gen != nil:
		data = b.gen(b.idx)
	case len(b.frames) > 0:
		if b.idx < len(b.frames) {
			data = b.frames[b.idx]
		} else {
			data = b.frames[len(b.frames)-1]
		}
	}
	b.idx++
	if len(data) == 0 {
		return errors.New("no scripted frame")
	}
	return os.WriteFile(path, data, 0o600)
}

func TestParseUITreeRows(t *testing.T) {
	raw := strings.Join([]string{
		"button\tSubmit\t\t100\t200\t80\t30\tfocused",
		"edit\tSearch\tquery\t10\t20\t100\t24\tfocused,disabled",
		"\t\t\t0\t0\t10\t10\t",
		"button\tbad\t\tx\t0\t10\t10\t",
		"button\tzero\t\t0\t0\t0\t10\t",
		"window\tA\tB\t-100\t-50\t40\t20\t",
		"button\t  multi line  \t\t5\t6\t10\t8\t",
	}, "\n")
	got := parseUITreeRows(raw, 10)
	if len(got) != 4 {
		t.Fatalf("parsed %d controls, want 4: %+v", len(got), got)
	}
	first := got[0]
	if first.Role != "button" || first.Text != "Submit" || !first.Focused || first.Disabled {
		t.Fatalf("first control = %+v", first)
	}
	if first.X != 140 || first.Y != 215 || first.Width != 80 || first.Height != 30 {
		t.Fatalf("center coordinates = (%d,%d) %dx%d, want (140,215) 80x30", first.X, first.Y, first.Width, first.Height)
	}
	second := got[1]
	if second.Role != "edit" || second.Text != "Search" || second.Value != "query" || !second.Focused || !second.Disabled {
		t.Fatalf("second control = %+v", second)
	}
	if second.X != 60 || second.Y != 32 {
		t.Fatalf("second center = (%d,%d), want (60,32)", second.X, second.Y)
	}
	negative := got[2]
	if negative.Role != "window" || negative.X != -80 || negative.Y != -40 {
		t.Fatalf("negative-origin control = %+v", negative)
	}
	cleaned := got[3]
	if cleaned.Text != "multi line" {
		t.Fatalf("tab/newline cleaning failed: %q", cleaned.Text)
	}
	if limited := parseUITreeRows(raw, 1); len(limited) != 1 {
		t.Fatalf("maxControls=1 returned %d controls", len(limited))
	}
	if none := parseUITreeRows("", 10); len(none) != 0 {
		t.Fatalf("empty rows returned %d controls", len(none))
	}
}

func TestSessionUITree(t *testing.T) {
	fake := &fakeBackend{available: true, uiControls: []Control{
		{Role: "button", Text: "OK", X: 5, Y: 6, Width: 10, Height: 8, Focused: true},
	}}
	sess := NewWithBackend(t.TempDir(), fake)
	got, err := sess.UITree(context.Background(), 0)
	if err != nil {
		t.Fatalf("UITree: %v", err)
	}
	if len(got) != 1 || got[0].Role != "button" || got[0].X != 5 || got[0].Y != 6 || !got[0].Focused {
		t.Fatalf("UITree = %+v", got)
	}

	broken := &fakeBackend{available: true, uiErr: errors.New("uia unavailable")}
	if _, err := NewWithBackend(t.TempDir(), broken).UITree(context.Background(), 10); err == nil {
		t.Fatal("backend error should propagate")
	}
	unavailable := NewWithBackend(t.TempDir(), &fakeBackend{available: false})
	if _, err := unavailable.UITree(context.Background(), 10); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unavailable backend error = %v, want ErrUnavailable", err)
	}
}

func TestComparePNGAndChangeTracker(t *testing.T) {
	base := color.RGBA{R: 10, G: 20, B: 30, A: 255}
	a := encodeSolidPNG(t, 10, 10, base)
	same := encodeSolidPNG(t, 10, 10, base)

	res, err := ComparePNG(a, same, 0)
	if err != nil {
		t.Fatalf("ComparePNG same: %v", err)
	}
	if res.Changed || res.ChangedPixels != 0 || res.TotalPixels != 100 || res.Width != 10 || res.Height != 10 {
		t.Fatalf("identical screenshots = %+v", res)
	}
	if res.BeforeSHA256 == "" || res.BeforeSHA256 != res.AfterSHA256 {
		t.Fatalf("identical hashes = %q / %q", res.BeforeSHA256, res.AfterSHA256)
	}

	oneDiff := encodeWithPixel(t, 10, 10, base, 5, 5, color.RGBA{R: 255, A: 255})
	res, err = ComparePNG(a, oneDiff, 0)
	if err != nil {
		t.Fatalf("ComparePNG one pixel: %v", err)
	}
	if !res.Changed || res.ChangedPixels != 1 || res.TotalPixels != 100 {
		t.Fatalf("one-pixel diff = %+v", res)
	}
	if res.ChangedRatio < 0.0099 || res.ChangedRatio > 0.0101 {
		t.Fatalf("changed ratio = %v, want 0.01", res.ChangedRatio)
	}
	if res.BeforeSHA256 == res.AfterSHA256 {
		t.Fatal("hashes should differ for a changed frame")
	}
	// Threshold above the observed ratio suppresses noise; a lower threshold keeps it.
	if res, err = ComparePNG(a, oneDiff, 0.02); err != nil || res.Changed {
		t.Fatalf("threshold 0.02 should suppress 1%% noise: %+v err=%v", res, err)
	}
	if res, err = ComparePNG(a, oneDiff, 0.005); err != nil || !res.Changed {
		t.Fatalf("threshold 0.005 should flag 1%% change: %+v err=%v", res, err)
	}

	resized := encodeSolidPNG(t, 10, 8, base)
	res, err = ComparePNG(a, resized, 0)
	if err != nil || !res.Changed || !res.SizeChanged || res.ChangedRatio != 1 {
		t.Fatalf("size change = %+v err=%v", res, err)
	}
	if _, err := ComparePNG([]byte("not-png"), oneDiff, 0); err == nil {
		t.Fatal("invalid PNG should fail")
	}

	tracker := NewChangeTracker()
	if tracker.HasBaseline() {
		t.Fatal("fresh tracker should have no baseline")
	}
	res, err = tracker.ComparePNG(a, 0)
	if err != nil || !res.BaselineInitialized || res.Changed {
		t.Fatalf("first compare should initialize baseline: %+v err=%v", res, err)
	}
	if !tracker.HasBaseline() || tracker.BaselineSHA256() != ImageSHA256(a) {
		t.Fatalf("baseline hash = %q, want %q", tracker.BaselineSHA256(), ImageSHA256(a))
	}
	res, err = tracker.ComparePNG(oneDiff, 0)
	if err != nil || !res.Changed || res.BeforeSHA256 != ImageSHA256(a) || res.AfterSHA256 != ImageSHA256(oneDiff) {
		t.Fatalf("tracker diff = %+v err=%v", res, err)
	}
	tracker.SetBaseline(oneDiff)
	if res, err = tracker.ComparePNG(oneDiff, 0); err != nil || res.Changed {
		t.Fatalf("after SetBaseline identical frame should not change: %+v err=%v", res, err)
	}
	if m := res.Map(); m["changed"] != false || m["changed_pixels"] != 0 {
		t.Fatalf("ChangeResult.Map = %+v", m)
	}
}

func TestWaitSettle(t *testing.T) {
	framesA := encodeSolidPNG(t, 10, 10, color.RGBA{R: 1, A: 255})
	framesB := encodeSolidPNG(t, 10, 10, color.RGBA{R: 200, G: 10, A: 255})
	backend := &scriptedCaptureBackend{
		fakeBackend: &fakeBackend{available: true, scale: 1, width: 100, height: 100},
		frames:      [][]byte{framesA, framesB},
	}
	sess := NewWithBackend(t.TempDir(), backend)
	opts := SettleOptions{Timeout: 2 * time.Second, Interval: 40 * time.Millisecond, StableFrames: 2}
	res, data, shot, err := sess.WaitSettle(context.Background(), nil, opts)
	if err != nil {
		t.Fatalf("WaitSettle: %v", err)
	}
	if !bytes.Equal(data, framesB) {
		t.Fatal("settled frame should be the stable B frame")
	}
	if shot == nil || shot.Width != 10 || shot.Height != 10 {
		t.Fatalf("settle screenshot metadata = %+v", shot)
	}
	// Frame 1 = A, frame 2..4 = B: two stable comparisons after B arrives.
	if res.Polls != 4 || res.Stable != 2 || res.SHA256 != ImageSHA256(framesB) {
		t.Fatalf("settle result = %+v, want polls=4 stable=2", res)
	}

	// Region is forwarded to the backend in native coordinates (scale 1).
	region := &Rect{X: 5, Y: 6, Width: 20, Height: 10}
	if _, _, _, err := sess.WaitSettle(context.Background(), region, SettleOptions{
		Timeout: 2 * time.Second, Interval: 40 * time.Millisecond, StableFrames: 1,
	}); err != nil {
		t.Fatalf("WaitSettle with region: %v", err)
	}
	if len(backend.regions) == 0 {
		t.Fatal("backend Capture was not called")
	}
	last := backend.regions[len(backend.regions)-1]
	if last == nil || *last != *region {
		t.Fatalf("capture region = %+v, want %+v", last, region)
	}

	// An always-changing screen must time out instead of claiming stability.
	cycling := &scriptedCaptureBackend{
		fakeBackend: &fakeBackend{available: true, scale: 1, width: 100, height: 100},
		gen: func(i int) []byte {
			if i%2 == 0 {
				return framesA
			}
			return framesB
		},
	}
	changing := NewWithBackend(t.TempDir(), cycling)
	_, _, _, err = changing.WaitSettle(context.Background(), nil, SettleOptions{
		Timeout: 120 * time.Millisecond, Interval: 40 * time.Millisecond, StableFrames: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "仍在变化") {
		t.Fatalf("changing screen error = %v, want timeout", err)
	}
}

func TestRunProgramCompositeActions(t *testing.T) {
	frameA := encodeSolidPNG(t, 10, 10, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	frameB := encodeSolidPNG(t, 10, 10, color.RGBA{R: 200, G: 10, B: 10, A: 255})
	fake := &fakeBackend{
		available: true, scale: 2, width: 200, height: 100,
		uiControls: []Control{
			{Role: "button", Text: "Submit", X: 60, Y: 50, Width: 40, Height: 20, Focused: true},
			{Role: "edit", Text: "Name", X: 120, Y: 40, Width: 80, Height: 24},
		},
	}
	backend := &scriptedCaptureBackend{fakeBackend: fake, frames: [][]byte{frameA, frameB}}
	sess := NewWithBackend(t.TempDir(), backend)

	saved := 0
	source := `
var tree = computer.uiTree();
var shot1 = computer.screenshot();
computer.click(100, 50, {button: "left", count: 1});
computer.move(40, 20);
computer.type("你好");
computer.key("ctrl+a");
computer.scroll("down", 2);
computer.drag(2, 4, 8, 10);
var settled = computer.waitSettle({timeout_ms: 2000, interval_ms: 40, stable_frames: 2});
var d = computer.diff();
var shot2 = computer.screenshot({window: "Fake"});
var wins = computer.windows("Fake");
({tree: tree.length, first: tree[0].role, first_x: tree[0].x,
  settled: settled.settled, polls: settled.polls,
  changed: d.changed, ratio: d.changed_ratio,
  before: shot1.sha256, after: shot2.sha256,
  shot_path: shot1.path, wins: wins.length});
`
	res, err := sess.RunProgram(context.Background(), source, ProgramOptions{
		Timeout: 15 * time.Second,
		MaxOps:  40,
		SaveScreenshot: func(pngData []byte) (string, string, error) {
			saved++
			return "saved-frame.png", ImageSHA256(pngData), nil
		},
	})
	if err != nil {
		t.Fatalf("RunProgram: %v", err)
	}
	if saved != 2 {
		t.Fatalf("screenshot saver called %d times, want 2", saved)
	}
	if res.Operations != 12 {
		t.Fatalf("operations = %d, want 12 (one per computer.* call)", res.Operations)
	}
	for _, want := range []string{
		`"tree":2`, `"first":"button"`, `"first_x":60`, `"settled":true`, `"polls":3`,
		`"changed":true`, `"wins":1`, `"shot_path":"saved-frame.png"`,
		`"before":"` + ImageSHA256(frameA) + `"`, `"after":"` + ImageSHA256(frameB) + `"`,
	} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("program output missing %q:\n%s", want, res.Output)
		}
	}
	if fake.lastClick != [3]int{50, 25, 1} || fake.lastBtn != "left" {
		t.Fatalf("click = %v button=%s, want [50 25 1] left", fake.lastClick, fake.lastBtn)
	}
	if fake.lastMove != [2]int{20, 10} {
		t.Fatalf("move = %v, want [20 10]", fake.lastMove)
	}
	if fake.lastType != "你好" {
		t.Fatalf("type = %q", fake.lastType)
	}
	if fake.lastKey.String() != "ctrl+a" {
		t.Fatalf("key = %q", fake.lastKey.String())
	}
	if fake.lastScroll != [4]int{NoCoord, NoCoord, 0, -2} {
		t.Fatalf("scroll = %v", fake.lastScroll)
	}
	if fake.lastDrag != [4]int{1, 2, 4, 5} {
		t.Fatalf("drag = %v, want [1 2 4 5]", fake.lastDrag)
	}
}

func TestRunProgramLimitsAndCatchableErrors(t *testing.T) {
	fake := &fakeBackend{available: true, scale: 1, width: 100, height: 100}
	sess := NewWithBackend(t.TempDir(), fake)

	_, err := sess.RunProgram(context.Background(), `computer.wait(1); computer.wait(1); computer.wait(1);`, ProgramOptions{
		Timeout: 5 * time.Second, MaxOps: 2,
	})
	le, ok := ptc.IsLimit(err)
	if !ok || le.Kind != ptc.LimitOperations {
		t.Fatalf("op quota error = %v, want LimitOperations", err)
	}

	res, err := sess.RunProgram(context.Background(), `
var caught = false;
try { computer.key("hyper+x"); } catch (e) { caught = true; }
caught;
`, ProgramOptions{Timeout: 5 * time.Second, MaxOps: 5})
	if err != nil {
		t.Fatalf("catchable error program failed: %v", err)
	}
	if res.Output != "true" {
		t.Fatalf("caught = %q, want true", res.Output)
	}

	res, err = sess.RunProgram(context.Background(), `computer.scroll("diagonal", 1);`, ProgramOptions{
		Timeout: 5 * time.Second, MaxOps: 5,
	})
	if err == nil {
		t.Fatalf("invalid scroll direction should throw, got %+v", res)
	}
}

type delayedUIControlsBackend struct {
	*fakeBackend
	mu     sync.Mutex
	calls  int
	after  int
	target []Control
}

func (d *delayedUIControlsBackend) UITree(ctx context.Context, maxControls int) ([]Control, error) {
	d.mu.Lock()
	d.calls++
	ready := d.calls >= d.after
	d.mu.Unlock()
	if ready {
		return d.target, nil
	}
	return nil, nil
}

func TestMatchFindAndClickControlWithRetry(t *testing.T) {
	controls := []Control{
		{Role: "button", Text: "Submit Form", X: 10, Y: 10, Width: 20, Height: 10},
		{Role: "button", Text: "Submit", X: 40, Y: 20, Width: 20, Height: 10, Disabled: true},
		{Role: "button", Text: "Submit", X: 80, Y: 60, Width: 40, Height: 20, Focused: true},
	}
	got, ok := MatchControl(controls, "button", "submit")
	if !ok || got.X != 80 || got.Y != 60 {
		t.Fatalf("MatchControl = %+v ok=%v, want enabled exact match at (80,60)", got, ok)
	}

	fake := &fakeBackend{available: true, scale: 2, width: 400, height: 300}
	delayed := &delayedUIControlsBackend{
		fakeBackend: fake,
		after:       3,
		target:      []Control{{Role: "button", Text: "Continue", X: 100, Y: 80, Width: 40, Height: 20}},
	}
	sess := NewWithBackend(t.TempDir(), delayed)
	ctrl, err := sess.ClickControl(context.Background(), "button", "Continue", "left", 1, 500)
	if err != nil {
		t.Fatalf("ClickControl: %v", err)
	}
	if ctrl.X != 100 || ctrl.Y != 80 || fake.lastClick != [3]int{50, 40, 1} {
		t.Fatalf("ClickControl ctrl=%+v lastClick=%v, want (100,80)->scaled [50 40 1]", ctrl, fake.lastClick)
	}

	res, err := sess.RunProgram(context.Background(), `
var found = computer.findControl({role: "button", text: "Continue"});
var clicked = computer.clickControl({role: "button", text: "Continue"});
({fx: found.x, clicked: clicked.clicked});
`, ProgramOptions{Timeout: 5 * time.Second, MaxOps: 5})
	if err != nil {
		t.Fatalf("RunProgram clickControl: %v", err)
	}
	if !strings.Contains(res.Output, `"fx":100`) || !strings.Contains(res.Output, `"clicked":true`) {
		t.Fatalf("unexpected program output: %s", res.Output)
	}
}
