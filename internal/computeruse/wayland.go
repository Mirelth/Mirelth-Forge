//go:build linux

package computeruse

import (
	"os"
	"strings"
)

// linuxWaylandSession reports whether the current session is Wayland (or an
// XWayland session where native Wayland input tools are preferred).
func linuxWaylandSession() bool {
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != "" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(os.Getenv("XDG_SESSION_TYPE")), "wayland")
}

// chooseLinuxInputBackend picks xdotool (X11), ydotool (Wayland pointer+key),
// or wtype (Wayland text-only fallback) based on availability and session.
func chooseLinuxInputBackend(lookPath func(string) (string, error), wayland bool) string {
	has := func(name string) bool {
		if lookPath == nil {
			return false
		}
		_, err := lookPath(name)
		return err == nil
	}
	if wayland {
		if has("ydotool") {
			return "ydotool"
		}
		if has("wtype") {
			return "wtype"
		}
		if has("xdotool") {
			return "xdotool"
		}
		return ""
	}
	if has("xdotool") {
		return "xdotool"
	}
	if has("ydotool") {
		return "ydotool"
	}
	if has("wtype") {
		return "wtype"
	}
	return ""
}

var waylandModifierKeys = map[string]string{
	"ctrl": "KEY_LEFTCTRL", "control": "KEY_LEFTCTRL",
	"shift": "KEY_LEFTSHIFT",
	"alt":   "KEY_LEFTALT", "option": "KEY_LEFTALT",
	"meta": "KEY_LEFTMETA", "super": "KEY_LEFTMETA", "cmd": "KEY_LEFTMETA", "win": "KEY_LEFTMETA",
}

var waylandSpecialKeys = map[string]string{
	"enter": "KEY_ENTER", "return": "KEY_ENTER", "ret": "KEY_ENTER",
	"esc": "KEY_ESC", "escape": "KEY_ESC",
	"backspace": "KEY_BACKSPACE", "bs": "KEY_BACKSPACE",
	"tab":   "KEY_TAB",
	"space": "KEY_SPACE",
	"del":   "KEY_DELETE", "delete": "KEY_DELETE",
	"ins": "KEY_INSERT", "insert": "KEY_INSERT",
	"up": "KEY_UP", "down": "KEY_DOWN", "left": "KEY_LEFT", "right": "KEY_RIGHT",
	"home": "KEY_HOME", "end": "KEY_END",
	"pageup": "KEY_PAGEUP", "pgup": "KEY_PAGEUP",
	"pagedown": "KEY_PAGEDOWN", "pgdn": "KEY_PAGEDOWN",
	"capslock": "KEY_CAPSLOCK",
	"f1": "KEY_F1", "f2": "KEY_F2", "f3": "KEY_F3", "f4": "KEY_F4",
	"f5": "KEY_F5", "f6": "KEY_F6", "f7": "KEY_F7", "f8": "KEY_F8",
	"f9": "KEY_F9", "f10": "KEY_F10", "f11": "KEY_F11", "f12": "KEY_F12",
}

// ydotoolKeySpec converts a Forge KeyCombo into ydotool's evdev KEY_* syntax
// (for example "KEY_LEFTCTRL+KEY_ENTER"). It never emits X11 keysyms.
func ydotoolKeySpec(combo KeyCombo) string {
	parts := make([]string, 0, len(combo.Mods)+1)
	for _, mod := range combo.Mods {
		m := strings.ToLower(strings.TrimSpace(mod))
		if mapped, ok := waylandModifierKeys[m]; ok {
			parts = append(parts, mapped)
		} else if m != "" {
			parts = append(parts, "KEY_"+strings.ToUpper(strings.ReplaceAll(m, " ", "_")))
		}
	}
	key := strings.TrimSpace(combo.Key)
	low := strings.ToLower(key)
	if mapped, ok := waylandModifierKeys[low]; ok {
		parts = append(parts, mapped)
	} else if mapped, ok := waylandSpecialKeys[low]; ok {
		parts = append(parts, mapped)
	} else if strings.HasPrefix(strings.ToUpper(key), "KEY_") {
		parts = append(parts, strings.ToUpper(key))
	} else {
		parts = append(parts, "KEY_"+strings.ToUpper(strings.ReplaceAll(key, "-", "_")))
	}
	return strings.Join(parts, "+")
}
