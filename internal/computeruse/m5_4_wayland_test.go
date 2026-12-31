//go:build linux

package computeruse

import (
	"errors"
	"testing"
)

func TestWaylandInputBackendSelectionAndKeySpec(t *testing.T) {
	avail := func(names ...string) func(string) (string, error) {
		set := map[string]bool{}
		for _, n := range names {
			set[n] = true
		}
		return func(name string) (string, error) {
			if set[name] {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		}
	}
	if got := chooseLinuxInputBackend(avail("xdotool", "ydotool", "wtype"), true); got != "ydotool" {
		t.Fatalf("wayland with ydotool = %q", got)
	}
	if got := chooseLinuxInputBackend(avail("xdotool", "wtype"), true); got != "wtype" {
		t.Fatalf("wayland with wtype fallback = %q", got)
	}
	if got := chooseLinuxInputBackend(avail("xdotool", "ydotool"), false); got != "xdotool" {
		t.Fatalf("x11 with xdotool = %q", got)
	}
	if got := chooseLinuxInputBackend(avail(), true); got != "" {
		t.Fatalf("wayland without tools = %q, want empty", got)
	}
	spec := ydotoolKeySpec(KeyCombo{Mods: []string{"ctrl", "shift"}, Key: "c"})
	if spec != "KEY_LEFTCTRL+KEY_LEFTSHIFT+KEY_C" {
		t.Fatalf("ydotool key spec = %q", spec)
	}
	spec = ydotoolKeySpec(KeyCombo{Mods: []string{"meta"}, Key: "Return"})
	if spec != "KEY_LEFTMETA+KEY_ENTER" {
		t.Fatalf("ydotool key spec meta/return = %q, want KEY_LEFTMETA+KEY_ENTER", spec)
	}
	if got := ydotoolKeySpec(KeyCombo{Key: "esc"}); got != "KEY_ESC" {
		t.Fatalf("ydotool esc = %q, want KEY_ESC", got)
	}
	if got := ydotoolKeySpec(KeyCombo{Key: "backspace"}); got != "KEY_BACKSPACE" {
		t.Fatalf("ydotool backspace = %q, want KEY_BACKSPACE", got)
	}
}
