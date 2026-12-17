//go:build !windows && !darwin && !linux

package computeruse

import (
	"context"
	"runtime"
)

type unsupportedBackend struct{}

func newPlatformBackend() Backend { return &unsupportedBackend{} }

func (b *unsupportedBackend) Name() string    { return "unsupported-" + runtime.GOOS }
func (b *unsupportedBackend) Available() bool { return false }

func (b *unsupportedBackend) ScreenSize(context.Context) (int, int, float64, error) {
	return 0, 0, 0, ErrUnavailable
}
func (b *unsupportedBackend) Displays(context.Context) ([]Display, error)  { return nil, ErrUnavailable }
func (b *unsupportedBackend) Windows(context.Context) ([]Window, error)    { return nil, ErrUnavailable }
func (b *unsupportedBackend) FocusWindow(context.Context, string) error    { return ErrUnavailable }
func (b *unsupportedBackend) Capture(context.Context, string, *Rect) error { return ErrUnavailable }
func (b *unsupportedBackend) Move(context.Context, int, int) error         { return ErrUnavailable }
func (b *unsupportedBackend) Click(context.Context, int, int, string, int) error {
	return ErrUnavailable
}
func (b *unsupportedBackend) Drag(context.Context, int, int, int, int, string) error {
	return ErrUnavailable
}
func (b *unsupportedBackend) Type(context.Context, string) error  { return ErrUnavailable }
func (b *unsupportedBackend) Key(context.Context, KeyCombo) error { return ErrUnavailable }
func (b *unsupportedBackend) Scroll(context.Context, int, int, int, int) error {
	return ErrUnavailable
}
func (b *unsupportedBackend) UITree(context.Context, int) ([]Control, error) {
	return nil, ErrUnavailable
}
