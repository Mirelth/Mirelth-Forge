// Package computeruse provides zero-CGO desktop automation for the coding agent:
// screen capture plus mouse/keyboard input. It shells out to the operating
// system's native tooling (PowerShell/GDI on Windows, screencapture/osascript on
// macOS, grim/gnome-screenshot/ImageMagick + xdotool on Linux) so the Forge
// binary stays CGO-free.
//
// Coordinates are always expressed in screenshot pixel space (origin 0,0 of the
// primary display). On HiDPI platforms the session converts them to the native
// input coordinate space using the detected scale factor.
package computeruse

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"image"
	_ "image/png" // register PNG decoder for screenshot metadata
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// maxScreenshots bounds the on-disk screenshot ring so long computer-use
	// sessions cannot grow ~/.forge without limit.
	maxScreenshots = 50
	// maxTypedRunes bounds a single computer_type payload. Kept well below the
	// Windows 32767-UTF-16-unit command-line limit because the text is embedded
	// in the PowerShell script argument.
	maxTypedRunes = 8000
)

// ErrUnavailable is returned when no supported desktop backend exists on the host.
var ErrUnavailable = errors.New("当前平台未找到可用的桌面自动化后端（Windows PowerShell / macOS screencapture / Linux grim·xdotool 等）")

// NoCoord marks an omitted scroll position. It is far outside any real
// (possibly negative) multi-monitor coordinate.
const NoCoord = -1 << 30

// Rect is a region in screenshot pixel coordinates.
type Rect struct {
	X      int
	Y      int
	Width  int
	Height int
}

// Screenshot describes a captured image on disk.
type Screenshot struct {
	Path       string
	Width      int
	Height     int
	Bytes      int64
	Scale      float64
	OriginX    int
	OriginY    int
	Backend    string
	CapturedAt time.Time
}

// KeyCombo is a parsed keyboard shortcut such as "ctrl+shift+t".
type KeyCombo struct {
	Mods []string // ctrl | alt | shift | meta
	Key  string   // normalized key name or a single printable character
}

// String renders the combo in the canonical "ctrl+shift+t" form.
func (k KeyCombo) String() string {
	parts := make([]string, 0, len(k.Mods)+1)
	parts = append(parts, k.Mods...)
	parts = append(parts, k.Key)
	return strings.Join(parts, "+")
}

// Display describes a monitor in absolute virtual-screen pixel coordinates.
// Secondary monitors to the left/top of the primary may have negative X/Y.
type Display struct {
	Index   int    `json:"index"`
	Name    string `json:"name"`
	Primary bool   `json:"primary"`
	X       int    `json:"x"`
	Y       int    `json:"y"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
}

// Window describes a top-level window with absolute virtual-screen bounds.
// ID is backend-specific but stable enough to pass to FocusWindow.
type Window struct {
	ID     string `json:"id"`
	PID    int    `json:"pid,omitempty"`
	Title  string `json:"title"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// Backend is the platform-specific desktop driver. All coordinates are in the
// native input space of the operating system (session converts pixel→native).
type Backend interface {
	Name() string
	Available() bool
	// ScreenSize reports the primary display in screenshot pixel units and the
	// number of pixels per native input unit.
	ScreenSize(ctx context.Context) (width, height int, scale float64, err error)
	Displays(ctx context.Context) ([]Display, error)
	Windows(ctx context.Context) ([]Window, error)
	FocusWindow(ctx context.Context, id string) error
	Capture(ctx context.Context, path string, region *Rect) error
	Move(ctx context.Context, x, y int) error
	Click(ctx context.Context, x, y int, button string, count int) error
	Drag(ctx context.Context, fromX, fromY, toX, toY int, button string) error
	Type(ctx context.Context, text string) error
	Key(ctx context.Context, combo KeyCombo) error
	// Scroll scrolls by amount wheel steps; positive dy scrolls up, positive dx
	// scrolls right. Pass NoCoord for x/y to keep the current pointer position.
	Scroll(ctx context.Context, x, y, dx, dy int) error
	// UITree enumerates interactive controls of the focused window in absolute
	// virtual-screen pixel coordinates (at most maxControls rows).
	UITree(ctx context.Context, maxControls int) ([]Control, error)
}

// Session serializes desktop actions and converts screenshot coordinates into
// native input coordinates.
type Session struct {
	mu      sync.Mutex
	dataDir string
	shotDir string
	backend Backend
	scale   float64
	screenW int
	screenH int
}

// New creates a session using the platform backend.
func New(dataDir string) *Session {
	return newSession(dataDir, newPlatformBackend())
}

// NewWithBackend injects a backend (used by tests).
func NewWithBackend(dataDir string, backend Backend) *Session {
	return newSession(dataDir, backend)
}

func newSession(dataDir string, backend Backend) *Session {
	return &Session{
		dataDir: dataDir,
		shotDir: filepath.Join(dataDir, "computer", "screenshots"),
		backend: backend,
	}
}

// Available reports whether a usable desktop backend exists on this host.
func (s *Session) Available() bool {
	return s != nil && s.backend != nil && s.backend.Available()
}

// BackendName returns the backend identifier (empty when unavailable).
func (s *Session) BackendName() string {
	if s == nil || s.backend == nil {
		return ""
	}
	return s.backend.Name()
}

// Close releases backend resources (e.g. the persistent Windows helper process).
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if closer, ok := s.backend.(interface{ Close() error }); ok {
		return closer.Close()
	}
	return nil
}

// ScreenshotDir is where captured images are stored.
func (s *Session) ScreenshotDir() string {
	if s == nil {
		return ""
	}
	return s.shotDir
}

// ScreenInfo returns the primary display size in screenshot pixels plus the
// pixel-per-native-unit scale.
func (s *Session) ScreenInfo(ctx context.Context) (width, height int, scale float64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return 0, 0, 0, ErrUnavailable
	}
	w, h, sc, err := s.backend.ScreenSize(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	if sc <= 0 {
		sc = 1
	}
	if w > 0 {
		s.screenW, s.screenH = w, h
	}
	s.scale = sc
	return w, h, sc, nil
}

// Displays lists monitors in absolute virtual-screen pixel coordinates.
func (s *Session) Displays(ctx context.Context) ([]Display, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return nil, ErrUnavailable
	}
	return s.backend.Displays(ctx)
}

// Windows lists visible top-level windows.
func (s *Session) Windows(ctx context.Context) ([]Window, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return nil, ErrUnavailable
	}
	return s.backend.Windows(ctx)
}

// FocusWindow activates a window previously returned by Windows.
func (s *Session) FocusWindow(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return ErrUnavailable
	}
	if strings.TrimSpace(id) == "" {
		return errors.New("窗口 ID 不能为空")
	}
	return s.backend.FocusWindow(ctx, id)
}

const (
	defaultControlRetryMS = 600
	maxControlRetryMS     = 5000
	controlPollInterval   = 50 * time.Millisecond
)

// FindControl polls UITree until a control matching role/text appears or retryMS elapses.
func (s *Session) FindControl(ctx context.Context, role, text string, retryMS int) (Control, error) {
	if strings.TrimSpace(role) == "" && strings.TrimSpace(text) == "" {
		return Control{}, errors.New("findControl requires role or text")
	}
	if retryMS <= 0 {
		retryMS = defaultControlRetryMS
	}
	if retryMS > maxControlRetryMS {
		retryMS = maxControlRetryMS
	}
	deadline := time.Now().Add(time.Duration(retryMS) * time.Millisecond)
	for {
		controls, err := s.UITree(ctx, DefaultUITreeMaxControls)
		if err != nil {
			return Control{}, err
		}
		if c, ok := MatchControl(controls, role, text); ok {
			return c, nil
		}
		if time.Now().After(deadline) {
			return Control{}, fmt.Errorf("control not found (role=%q text=%q)", role, text)
		}
		select {
		case <-ctx.Done():
			return Control{}, ctx.Err()
		case <-time.After(controlPollInterval):
		}
	}
}

// ClickControl locates a control semantically via UITree and clicks its center.
func (s *Session) ClickControl(ctx context.Context, role, text, button string, count, retryMS int) (Control, error) {
	ctrl, err := s.FindControl(ctx, role, text, retryMS)
	if err != nil {
		return Control{}, err
	}
	if count < 1 {
		count = 1
	}
	if count > 3 {
		count = 3
	}
	if err := s.Click(ctx, ctrl.X, ctrl.Y, button, count); err != nil {
		return Control{}, err
	}
	return ctrl, nil
}

// Screenshot captures the full display, or region when non-nil.
func (s *Session) Screenshot(ctx context.Context, region *Rect) (*Screenshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return nil, ErrUnavailable
	}
	if region != nil && (region.Width <= 0 || region.Height <= 0) {
		// Negative X/Y is valid on multi-monitor setups (secondary displays to
		// the left/top of the primary have negative virtual-screen origins).
		return nil, fmt.Errorf("无效的截图区域：宽高必须为正（收到 %+v）", *region)
	}
	scale := s.ensureScaleLocked(ctx)
	if err := os.MkdirAll(s.shotDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建截图目录失败：%w", err)
	}
	path := filepath.Join(s.shotDir, fmt.Sprintf("shot-%s-%s.png", time.Now().Format("20060102-150405.000"), randHex()))
	var nativeRegion *Rect
	if region != nil {
		r := &Rect{
			X:      int(math.Round(float64(region.X) / scale)),
			Y:      int(math.Round(float64(region.Y) / scale)),
			Width:  int(math.Round(float64(region.Width) / scale)),
			Height: int(math.Round(float64(region.Height) / scale)),
		}
		if r.Width <= 0 {
			r.Width = 1
		}
		if r.Height <= 0 {
			r.Height = 1
		}
		nativeRegion = r
	}
	if err := s.backend.Capture(ctx, path, nativeRegion); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("读取截图失败：%w", err)
	}
	imgCfg, _, decErr := image.DecodeConfig(f)
	_ = f.Close()
	if decErr != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("截图格式无法识别：%w", decErr)
	}
	var size int64
	if fi, statErr := os.Stat(path); statErr == nil {
		size = fi.Size()
	}
	shot := &Screenshot{
		Path:       path,
		Width:      imgCfg.Width,
		Height:     imgCfg.Height,
		Bytes:      size,
		Scale:      scale,
		Backend:    s.backend.Name(),
		CapturedAt: time.Now(),
	}
	if region != nil {
		shot.OriginX, shot.OriginY = region.X, region.Y
	}
	s.pruneLocked()
	return shot, nil
}

// Move moves the mouse pointer to (x,y) in screenshot pixel space.
func (s *Session) Move(ctx context.Context, x, y int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return ErrUnavailable
	}
	nx, ny := s.toNativeLocked(ctx, x, y)
	return s.backend.Move(ctx, nx, ny)
}

// Click clicks at (x,y) in screenshot pixel space.
func (s *Session) Click(ctx context.Context, x, y int, button string, count int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return ErrUnavailable
	}
	btn, err := normalizeButton(button)
	if err != nil {
		return err
	}
	if count < 1 {
		count = 1
	}
	if count > 3 {
		count = 3
	}
	nx, ny := s.toNativeLocked(ctx, x, y)
	return s.backend.Click(ctx, nx, ny, btn, count)
}

// Drag drags from one point to another in screenshot pixel space.
func (s *Session) Drag(ctx context.Context, fromX, fromY, toX, toY int, button string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return ErrUnavailable
	}
	btn, err := normalizeButton(button)
	if err != nil {
		return err
	}
	nx1, ny1 := s.toNativeLocked(ctx, fromX, fromY)
	nx2, ny2 := s.toNativeLocked(ctx, toX, toY)
	return s.backend.Drag(ctx, nx1, ny1, nx2, ny2, btn)
}

// Type types literal text into the focused window (Unicode-safe).
func (s *Session) Type(ctx context.Context, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return ErrUnavailable
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("输入文本不能为空")
	}
	if utf8.RuneCountInString(text) > maxTypedRunes {
		return fmt.Errorf("输入文本超过 %d 字符上限", maxTypedRunes)
	}
	return s.backend.Type(ctx, text)
}

// Key sends a keyboard shortcut such as "ctrl+c" or "enter".
func (s *Session) Key(ctx context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return ErrUnavailable
	}
	combo, err := ParseKeyCombo(key)
	if err != nil {
		return err
	}
	return s.backend.Key(ctx, combo)
}

// Scroll scrolls the wheel. Positive dy scrolls up, positive dx scrolls right.
// x or y < 0 leaves the pointer where it is.
func (s *Session) Scroll(ctx context.Context, x, y, dx, dy int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return ErrUnavailable
	}
	if dx == 0 && dy == 0 {
		return errors.New("滚动方向不能为空")
	}
	nx, ny := NoCoord, NoCoord
	if x != NoCoord && y != NoCoord {
		nx, ny = s.toNativeLocked(ctx, x, y)
	}
	return s.backend.Scroll(ctx, nx, ny, dx, dy)
}

// UITree enumerates interactive controls of the focused window. Coordinates
// are control centers in absolute virtual-screen screenshot pixels.
func (s *Session) UITree(ctx context.Context, maxControls int) ([]Control, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Available() {
		return nil, ErrUnavailable
	}
	if maxControls <= 0 {
		maxControls = DefaultUITreeMaxControls
	}
	if maxControls > MaxUITreeMaxControls {
		maxControls = MaxUITreeMaxControls
	}
	controls, err := s.backend.UITree(ctx, maxControls)
	if err != nil {
		return nil, err
	}
	if len(controls) > maxControls {
		controls = controls[:maxControls]
	}
	return controls, nil
}

func (s *Session) ensureScaleLocked(ctx context.Context) float64 {
	if s.scale > 0 {
		return s.scale
	}
	if s.backend != nil && s.backend.Available() {
		if w, h, sc, err := s.backend.ScreenSize(ctx); err == nil {
			if sc > 0 {
				s.scale = sc
			}
			if w > 0 {
				s.screenW, s.screenH = w, h
			}
		}
	}
	if s.scale <= 0 {
		s.scale = 1
	}
	return s.scale
}

func (s *Session) toNativeLocked(ctx context.Context, x, y int) (int, int) {
	scale := s.ensureScaleLocked(ctx)
	if scale <= 0 {
		scale = 1
	}
	return int(math.Round(float64(x) / scale)), int(math.Round(float64(y) / scale))
}

func (s *Session) pruneLocked() {
	entries, err := os.ReadDir(s.shotDir)
	if err != nil {
		return
	}
	type shotFile struct {
		path    string
		modTime time.Time
	}
	files := make([]shotFile, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "shot-") || !strings.HasSuffix(e.Name(), ".png") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		files = append(files, shotFile{path: filepath.Join(s.shotDir, e.Name()), modTime: info.ModTime()})
	}
	if len(files) <= maxScreenshots {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].modTime.After(files[j].modTime) })
	for _, f := range files[maxScreenshots:] {
		_ = os.Remove(f.path)
	}
}

func normalizeButton(button string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(button)) {
	case "", "left":
		return "left", nil
	case "right":
		return "right", nil
	case "middle":
		return "middle", nil
	default:
		return "", fmt.Errorf("不支持的鼠标按键 %q（支持 left/right/middle）", button)
	}
}

func randHex() string {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "0000"
	}
	return fmt.Sprintf("%04x", b)
}

var keyAliases = map[string]string{
	"control":  "ctrl",
	"option":   "alt",
	"command":  "meta",
	"cmd":      "meta",
	"win":      "meta",
	"super":    "meta",
	"return":   "enter",
	"escape":   "esc",
	"del":      "delete",
	"pgup":     "pageup",
	"pgdn":     "pagedown",
	"spacebar": "space",
}

var namedKeys = map[string]bool{
	"enter": true, "tab": true, "esc": true, "space": true, "backspace": true,
	"delete": true, "insert": true, "home": true, "end": true,
	"pageup": true, "pagedown": true,
	"up": true, "down": true, "left": true, "right": true,
	"f1": true, "f2": true, "f3": true, "f4": true, "f5": true, "f6": true,
	"f7": true, "f8": true, "f9": true, "f10": true, "f11": true, "f12": true,
	"f13": true, "f14": true, "f15": true, "f16": true, "f17": true, "f18": true,
	"f19": true, "f20": true, "f21": true, "f22": true, "f23": true, "f24": true,
}

// ParseKeyCombo parses "ctrl+shift+t", "alt+tab", "enter", "f5" etc.
func ParseKeyCombo(raw string) (KeyCombo, error) {
	trimmed := strings.TrimSpace(strings.ToLower(raw))
	if trimmed == "" {
		return KeyCombo{}, errors.New("按键组合不能为空")
	}
	parts := strings.Split(trimmed, "+")
	combo := KeyCombo{}
	seen := map[string]bool{}
	for i, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			return KeyCombo{}, fmt.Errorf("无效的按键组合 %q", raw)
		}
		if canonical, ok := keyAliases[token]; ok {
			token = canonical
		}
		if i < len(parts)-1 {
			switch token {
			case "ctrl", "alt", "shift", "meta":
				if !seen[token] {
					seen[token] = true
					combo.Mods = append(combo.Mods, token)
				}
			default:
				return KeyCombo{}, fmt.Errorf("无效的修饰键 %q（支持 ctrl/alt/shift/meta）", part)
			}
			continue
		}
		combo.Key = token
	}
	if combo.Key == "" {
		return KeyCombo{}, fmt.Errorf("按键组合 %q 缺少主键", raw)
	}
	if namedKeys[combo.Key] {
		return combo, nil
	}
	if utf8.RuneCountInString(combo.Key) == 1 {
		return combo, nil
	}
	return KeyCombo{}, fmt.Errorf("不支持的按键 %q", combo.Key)
}
