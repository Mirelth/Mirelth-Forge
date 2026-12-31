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

// ydotoolKeySpec converts a Forge KeyCombo into ydotool's comma-separated
// KEY_* syntax (for example "KEY_LEFTCTRL+KEY_C").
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
	} else {
		if mapped, ok := xdotoolKeys[key]; ok && strings.HasPrefix(mapped, "KEY_") {
			key = mapped
		} else if mapped, ok := xdotoolKeys[low]; ok && strings.HasPrefix(mapped, "KEY_") {
			key = mapped
		} else {
			key = "KEY_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
		}
		parts = append(parts, key)
	}
	return strings.Join(parts, "+")
}
