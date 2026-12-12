package tui

import (
	"bytes"
	"strings"
)

// Clipboard seams: tests replace these to exercise paste handling without
// touching the real OS clipboard.
var (
	readClipboardText  = ReadClipboardText
	readClipboardImage = PasteClipboardImage
)

// NormalizePasteText turns a raw clipboard payload into editor-ready text:
// newlines are unified across platforms, NUL and stray control bytes are
// dropped, and leaked bracketed-paste markers are stripped. Trailing newlines
// are removed so a paste never submits the prompt on its own.
func NormalizePasteText(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	raw = strings.ReplaceAll(raw, "\x1b[200~", "")
	raw = strings.ReplaceAll(raw, "\x1b[201~", "")
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r == '\n' || r == '\t' || r >= 0x20 {
			if r == 0x7f {
				continue
			}
			b.WriteRune(r)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// PasteLineCount reports how many lines normalized pasted text occupies.
func PasteLineCount(text string) int {
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

// LooksLikePasteBurst reports whether one raw terminal read looks like an
// unguarded paste from a terminal without bracketed-paste support. Such bursts
// must be inserted as one paste instead of being decoded key by key, otherwise
// a pasted newline submits the prompt and pasted text triggers shortcuts.
//
// A burst needs a meaningful text payload plus at least one line break. A run of
// pure line breaks (a held Enter key) is deliberately not a burst.
func LooksLikePasteBurst(data []byte) bool {
	if len(data) < 12 {
		return false
	}
	if bytes.IndexByte(data, 0x1b) >= 0 {
		// Escape sequences (arrow keys, bracketed paste markers) are decoded by ParseKeys.
		return false
	}
	content, breaks := 0, 0
	for _, b := range data {
		switch b {
		case '\r', '\n':
			breaks++
		case '\t':
		default:
			if b >= 0x20 && b != 0x7f {
				content++
			}
		}
	}
	if breaks == 0 || content < 6 {
		return false
	}
	return true
}
