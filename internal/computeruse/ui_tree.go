package computeruse

import (
	"strconv"
	"strings"
)

const (
	// DefaultUITreeMaxControls bounds a computer_ui_tree response.
	DefaultUITreeMaxControls = 120
	// MaxUITreeMaxControls is the hard cap accepted by Session.UITree.
	MaxUITreeMaxControls = 400
)

// Control is one interactive UI control from the focused window. X/Y are the
// exact center of the control's bounding box in absolute virtual-screen pixel
// coordinates (the same space computer_click/computer_move use).
type Control struct {
	Role     string `json:"role"`
	Text     string `json:"text,omitempty"`
	Value    string `json:"value,omitempty"`
	X        int    `json:"x"`
	Y        int    `json:"y"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Focused  bool   `json:"focused,omitempty"`
	Disabled bool   `json:"disabled,omitempty"`
}

// uiTreeRowFields is the column count of the normalized TSV protocol every
// platform backend emits:
//
//	role <TAB> text <TAB> value <TAB> x <TAB> y <TAB> width <TAB> height <TAB> flags
//
// x/y are the top-left corner of the control in screenshot pixel space; flags
// is a comma-separated list (focused, disabled).
const uiTreeRowFields = 8

// parseUITreeRows parses backend TSV rows into Controls, computing center
// coordinates and dropping malformed or zero-sized rows.
func parseUITreeRows(raw string, maxControls int) []Control {
	if maxControls <= 0 {
		maxControls = DefaultUITreeMaxControls
	}
	if maxControls > MaxUITreeMaxControls {
		maxControls = MaxUITreeMaxControls
	}
	var out []Control
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < uiTreeRowFields {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(fields[0]))
		if role == "" {
			continue
		}
		x, errX := strconv.Atoi(strings.TrimSpace(fields[3]))
		y, errY := strconv.Atoi(strings.TrimSpace(fields[4]))
		w, errW := strconv.Atoi(strings.TrimSpace(fields[5]))
		h, errH := strconv.Atoi(strings.TrimSpace(fields[6]))
		if errX != nil || errY != nil || errW != nil || errH != nil {
			continue
		}
		if w <= 0 || h <= 0 {
			continue
		}
		ctrl := Control{
			Role:   role,
			Text:   cleanUITreeField(fields[1]),
			Value:  cleanUITreeField(fields[2]),
			X:      x + w/2,
			Y:      y + h/2,
			Width:  w,
			Height: h,
		}
		for _, flag := range strings.Split(fields[7], ",") {
			switch strings.ToLower(strings.TrimSpace(flag)) {
			case "focused":
				ctrl.Focused = true
			case "disabled":
				ctrl.Disabled = true
			}
		}
		out = append(out, ctrl)
		if len(out) >= maxControls {
			break
		}
	}
	return out
}

func cleanUITreeField(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	replacer := strings.NewReplacer("\t", " ", "\r", " ", "\n", " ")
	return strings.TrimSpace(replacer.Replace(s))
}

// MatchControl finds the best matching control by optional role and text/value
// (case-insensitive). Precedence: exact text/value match > substring match,
// enabled > disabled, focused tie-breaker.
func MatchControl(controls []Control, role, text string) (Control, bool) {
	wantRole := strings.ToLower(strings.TrimSpace(role))
	wantText := strings.ToLower(strings.TrimSpace(text))
	if wantRole == "" && wantText == "" {
		return Control{}, false
	}
	bestScore := -1
	var best Control
	found := false
	for _, c := range controls {
		cRole := strings.ToLower(strings.TrimSpace(c.Role))
		if wantRole != "" && cRole != wantRole {
			continue
		}
		score := 0
		if wantText != "" {
			cText := strings.ToLower(strings.TrimSpace(c.Text))
			cVal := strings.ToLower(strings.TrimSpace(c.Value))
			switch {
			case cText == wantText || cVal == wantText:
				score += 100
			case strings.Contains(cText, wantText) || strings.Contains(cVal, wantText):
				score += 50
			default:
				continue
			}
		} else {
			score += 10
		}
		if !c.Disabled {
			score += 20
		}
		if c.Focused {
			score += 5
		}
		if !found || score > bestScore {
			bestScore = score
			best = c
			found = true
		}
	}
	return best, found
}
