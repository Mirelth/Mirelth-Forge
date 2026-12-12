package tui

import (
	"strings"
	"unicode"
)

// InputEditor manages a UTF-8 rune buffer, cursor offset, and prompt history.
type InputEditor struct {
	buf     []rune
	cursor  int
	history []string
	histIdx int // len(history) means editing fresh draft
	draft   string
}

func NewInputEditor() *InputEditor {
	return &InputEditor{}
}

func (e *InputEditor) Text() string { return string(e.buf) }
func (e *InputEditor) Cursor() int  { return e.cursor }
func (e *InputEditor) Len() int     { return len(e.buf) }

func (e *InputEditor) Set(s string) {
	e.buf = []rune(s)
	e.cursor = len(e.buf)
}

func (e *InputEditor) Clear() {
	e.buf = nil
	e.cursor = 0
	e.histIdx = len(e.history)
	e.draft = ""
}

func (e *InputEditor) Insert(r rune) {
	e.buf = append(e.buf, 0)
	copy(e.buf[e.cursor+1:], e.buf[e.cursor:])
	e.buf[e.cursor] = r
	e.cursor++
}

func (e *InputEditor) InsertString(s string) {
	rs := []rune(s)
	if len(rs) == 0 {
		return
	}
	next := make([]rune, len(e.buf)+len(rs))
	copy(next, e.buf[:e.cursor])
	copy(next[e.cursor:], rs)
	copy(next[e.cursor+len(rs):], e.buf[e.cursor:])
	e.buf = next
	e.cursor += len(rs)
}

func (e *InputEditor) Backspace() bool {
	if e.cursor == 0 {
		return false
	}
	e.buf = append(e.buf[:e.cursor-1], e.buf[e.cursor:]...)
	e.cursor--
	return true
}

func (e *InputEditor) Delete() bool {
	if e.cursor >= len(e.buf) {
		return false
	}
	e.buf = append(e.buf[:e.cursor], e.buf[e.cursor+1:]...)
	return true
}

func (e *InputEditor) MoveLeft() bool {
	if e.cursor == 0 {
		return false
	}
	e.cursor--
	return true
}

func (e *InputEditor) MoveRight() bool {
	if e.cursor >= len(e.buf) {
		return false
	}
	e.cursor++
	return true
}

func (e *InputEditor) InsertNewline() {
	e.Insert('\n')
}

func (e *InputEditor) LineCount() int {
	n := 1
	for _, r := range e.buf {
		if r == '\n' {
			n++
		}
	}
	return n
}

func (e *InputEditor) CursorLineCol() (lineIdx, colRunes int) {
	for i := 0; i < e.cursor && i < len(e.buf); i++ {
		if e.buf[i] == '\n' {
			lineIdx++
			colRunes = 0
		} else {
			colRunes++
		}
	}
	return lineIdx, colRunes
}

func (e *InputEditor) MoveLineUp() bool {
	lineIdx, col := e.CursorLineCol()
	if lineIdx == 0 {
		return false
	}
	// Find start of current line, then start of previous line
	curStart := e.cursor - col
	prevEnd := curStart - 1
	prevStart := prevEnd
	for prevStart > 0 && e.buf[prevStart-1] != '\n' {
		prevStart--
	}
	prevLen := prevEnd - prevStart
	if col > prevLen {
		col = prevLen
	}
	e.cursor = prevStart + col
	return true
}

func (e *InputEditor) MoveLineDown() bool {
	_, col := e.CursorLineCol()
	curEnd := e.cursor
	for curEnd < len(e.buf) && e.buf[curEnd] != '\n' {
		curEnd++
	}
	if curEnd >= len(e.buf) {
		return false
	}
	nextStart := curEnd + 1
	nextEnd := nextStart
	for nextEnd < len(e.buf) && e.buf[nextEnd] != '\n' {
		nextEnd++
	}
	nextLen := nextEnd - nextStart
	if col > nextLen {
		col = nextLen
	}
	e.cursor = nextStart + col
	return true
}

func (e *InputEditor) Lines() []string {
	return strings.Split(string(e.buf), "\n")
}

// MoveLineHome moves the cursor to the first rune of the current line, so
// Home/Ctrl+A behave the same on every platform for multi-line prompts.
func (e *InputEditor) MoveLineHome() bool {
	_, col := e.CursorLineCol()
	if col == 0 {
		return false
	}
	e.cursor -= col
	return true
}

// MoveLineEnd moves the cursor to the end of the current line, stopping before
// the newline that terminates it.
func (e *InputEditor) MoveLineEnd() bool {
	end := e.cursor
	for end < len(e.buf) && e.buf[end] != '\n' {
		end++
	}
	if end == e.cursor {
		return false
	}
	e.cursor = end
	return true
}

func (e *InputEditor) KillToEnd() {
	e.buf = e.buf[:e.cursor]
}

func (e *InputEditor) KillToStart() {
	e.buf = e.buf[e.cursor:]
	e.cursor = 0
}

func (e *InputEditor) KillWordBack() bool {
	if e.cursor == 0 {
		return false
	}
	i := e.cursor
	for i > 0 && unicode.IsSpace(e.buf[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(e.buf[i-1]) {
		i--
	}
	e.buf = append(e.buf[:i], e.buf[e.cursor:]...)
	e.cursor = i
	return true
}

func (e *InputEditor) PushHistory(s string) {
	if s == "" {
		return
	}
	if len(e.history) == 0 || e.history[len(e.history)-1] != s {
		e.history = append(e.history, s)
	}
	e.histIdx = len(e.history)
	e.draft = ""
}

func (e *InputEditor) HistoryPrev() bool {
	if len(e.history) == 0 || e.histIdx == 0 {
		return false
	}
	if e.histIdx == len(e.history) {
		e.draft = string(e.buf)
	}
	e.histIdx--
	e.Set(e.history[e.histIdx])
	return true
}

func (e *InputEditor) HistoryNext() bool {
	if e.histIdx >= len(e.history) {
		return false
	}
	e.histIdx++
	if e.histIdx == len(e.history) {
		e.Set(e.draft)
	} else {
		e.Set(e.history[e.histIdx])
	}
	return true
}

// ActiveSlashPrefix returns the typed `/cmd` prefix if the prompt begins with `/`
// and the cursor is still inside the first token.
func (e *InputEditor) ActiveSlashPrefix() (string, bool) {
	if len(e.buf) == 0 || e.buf[0] != '/' {
		return "", false
	}
	for i := 0; i < e.cursor && i < len(e.buf); i++ {
		if unicode.IsSpace(e.buf[i]) {
			return "", false
		}
	}
	end := e.cursor
	for end < len(e.buf) && !unicode.IsSpace(e.buf[end]) {
		end++
	}
	return string(e.buf[:end]), true
}

// ActiveAtToken detects an `@query` reference under or immediately left of cursor.
func (e *InputEditor) ActiveAtToken() (query string, start, end int, ok bool) {
	if e.cursor == 0 || len(e.buf) == 0 {
		return "", 0, 0, false
	}
	s := e.cursor
	for s > 0 && !unicode.IsSpace(e.buf[s-1]) {
		s--
	}
	if s >= len(e.buf) || e.buf[s] != '@' {
		return "", 0, 0, false
	}
	end = e.cursor
	for end < len(e.buf) && !unicode.IsSpace(e.buf[end]) {
		end++
	}
	return string(e.buf[s+1 : e.cursor]), s, end, true
}

// ApplyCompletion replaces the active slash command or @path token with insert.
func (e *InputEditor) ApplyCompletion(kind, insert string) bool {
	switch kind {
	case "slash":
		if _, ok := e.ActiveSlashPrefix(); !ok {
			return false
		}
		end := e.cursor
		for end < len(e.buf) && !unicode.IsSpace(e.buf[end]) {
			end++
		}
		insRunes := []rune(insert + " ")
		next := make([]rune, 0, len(insRunes)+len(e.buf)-end)
		next = append(next, insRunes...)
		next = append(next, e.buf[end:]...)
		e.buf = next
		e.cursor = len(insRunes)
		return true
	case "at":
		_, start, end, ok := e.ActiveAtToken()
		if !ok {
			return false
		}
		insRunes := []rune("@" + insert + " ")
		next := make([]rune, 0, start+len(insRunes)+len(e.buf)-end)
		next = append(next, e.buf[:start]...)
		next = append(next, insRunes...)
		next = append(next, e.buf[end:]...)
		e.buf = next
		e.cursor = start + len(insRunes)
		return true
	default:
		return false
	}
}
