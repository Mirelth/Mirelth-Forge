package tui

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

const (
	editorMaxUndo      = 64
	largePasteMinLines = 8
)

type editorSnapshot struct {
	buf    []rune
	cursor int
}

// InputEditor manages a UTF-8 rune buffer, cursor offset, undo stack,
// folded large-paste chips, and prompt history.
type InputEditor struct {
	buf         []rune
	cursor      int
	history     []string
	histIdx     int // len(history) means editing fresh draft
	draft       string
	undoStack   []editorSnapshot
	typeRun     int
	pasteChunks map[string]string
	pasteSeq    int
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

func (e *InputEditor) pushUndo() {
	cp := make([]rune, len(e.buf))
	copy(cp, e.buf)
	if n := len(e.undoStack); n > 0 && e.undoStack[n-1].cursor == e.cursor && string(e.undoStack[n-1].buf) == string(cp) {
		return
	}
	e.undoStack = append(e.undoStack, editorSnapshot{buf: cp, cursor: e.cursor})
	if len(e.undoStack) > editorMaxUndo {
		e.undoStack = e.undoStack[len(e.undoStack)-editorMaxUndo:]
	}
}

// Undo restores the previous editor snapshot.
func (e *InputEditor) Undo() bool {
	if len(e.undoStack) == 0 {
		return false
	}
	snap := e.undoStack[len(e.undoStack)-1]
	e.undoStack = e.undoStack[:len(e.undoStack)-1]
	e.buf = snap.buf
	e.cursor = snap.cursor
	if e.cursor > len(e.buf) {
		e.cursor = len(e.buf)
	}
	e.typeRun = 0
	return true
}

func (e *InputEditor) Clear() {
	if len(e.buf) > 0 {
		e.pushUndo()
	}
	e.buf = nil
	e.cursor = 0
	e.histIdx = len(e.history)
	e.draft = ""
	e.typeRun = 0
	e.pasteChunks = nil
}

func (e *InputEditor) Insert(r rune) {
	if e.typeRun == 0 || unicode.IsSpace(r) || unicode.IsPunct(r) {
		e.pushUndo()
		e.typeRun = 0
	}
	e.typeRun++
	if e.typeRun >= 8 {
		e.typeRun = 0
	}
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
	e.pushUndo()
	e.typeRun = 0
	next := make([]rune, len(e.buf)+len(rs))
	copy(next, e.buf[:e.cursor])
	copy(next[e.cursor:], rs)
	copy(next[e.cursor+len(rs):], e.buf[e.cursor:])
	e.buf = next
	e.cursor += len(rs)
}

// InsertLargePaste folds multi-line pastes (>= largePasteMinLines) into a
// compact chip token that ResolveText expands back to the original content.
func (e *InputEditor) InsertLargePaste(text string) (folded bool, lines int) {
	lines = PasteLineCount(text)
	if lines < largePasteMinLines {
		e.InsertString(text)
		return false, lines
	}
	if e.pasteChunks == nil {
		e.pasteChunks = map[string]string{}
	}
	e.pasteSeq++
	token := fmt.Sprintf(i18n.T("[已粘贴 #%d · %d 行]"), e.pasteSeq, lines)
	e.pasteChunks[token] = text
	e.InsertString(token)
	return true, lines
}

// ResolveText returns the prompt text with any folded paste chips expanded.
func (e *InputEditor) ResolveText() string {
	out := e.Text()
	for token, raw := range e.pasteChunks {
		out = strings.ReplaceAll(out, token, raw)
	}
	return out
}

func (e *InputEditor) Backspace() bool {
	if e.cursor == 0 {
		return false
	}
	e.pushUndo()
	e.typeRun = 0
	e.buf = append(e.buf[:e.cursor-1], e.buf[e.cursor:]...)
	e.cursor--
	return true
}

func (e *InputEditor) Delete() bool {
	if e.cursor >= len(e.buf) {
		return false
	}
	e.pushUndo()
	e.typeRun = 0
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

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

// MoveWordLeft moves the cursor to the start of the previous word.
func (e *InputEditor) MoveWordLeft() bool {
	if e.cursor == 0 {
		return false
	}
	i := e.cursor
	for i > 0 && !isWordRune(e.buf[i-1]) {
		i--
	}
	for i > 0 && isWordRune(e.buf[i-1]) {
		i--
	}
	if i == e.cursor {
		return false
	}
	e.cursor = i
	return true
}

// MoveWordRight moves the cursor past the next word boundary.
func (e *InputEditor) MoveWordRight() bool {
	n := len(e.buf)
	if e.cursor >= n {
		return false
	}
	i := e.cursor
	for i < n && !isWordRune(e.buf[i]) {
		i++
	}
	for i < n && isWordRune(e.buf[i]) {
		i++
	}
	if i == e.cursor {
		return false
	}
	e.cursor = i
	return true
}

func (e *InputEditor) InsertNewline() {
	e.pushUndo()
	e.typeRun = 0
	e.buf = append(e.buf, 0)
	copy(e.buf[e.cursor+1:], e.buf[e.cursor:])
	e.buf[e.cursor] = '\n'
	e.cursor++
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
	if e.cursor >= len(e.buf) {
		return
	}
	e.pushUndo()
	e.typeRun = 0
	e.buf = e.buf[:e.cursor]
}

func (e *InputEditor) KillToStart() {
	if e.cursor == 0 {
		return
	}
	e.pushUndo()
	e.typeRun = 0
	e.buf = e.buf[e.cursor:]
	e.cursor = 0
}

func (e *InputEditor) KillWordBack() bool {
	if e.cursor == 0 {
		return false
	}
	e.pushUndo()
	e.typeRun = 0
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

// History returns a copy of stored prompt history items.
func (e *InputEditor) History() []string {
	return append([]string(nil), e.history...)
}

// LoadHistory seeds deduplicated history items into the editor.
func (e *InputEditor) LoadHistory(items []string) {
	e.history = e.history[:0]
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if len(e.history) == 0 || e.history[len(e.history)-1] != s {
			e.history = append(e.history, s)
		}
	}
	if len(e.history) > maxPersistedHistory {
		e.history = e.history[len(e.history)-maxPersistedHistory:]
	}
	e.histIdx = len(e.history)
}

func (e *InputEditor) PushHistory(s string) {
	if s == "" {
		return
	}
	if len(e.history) == 0 || e.history[len(e.history)-1] != s {
		e.history = append(e.history, s)
	}
	if len(e.history) > maxPersistedHistory {
		e.history = e.history[len(e.history)-maxPersistedHistory:]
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
		e.pushUndo()
		e.typeRun = 0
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
		e.pushUndo()
		e.typeRun = 0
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
