package tui

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

// Clipboard seams: tests replace these to exercise paste handling without
// touching the real OS clipboard.
var (
	readClipboardText  = ReadClipboardText
	readClipboardImage = PasteClipboardImage
	writeClipboardText = WriteClipboardText
)

// NormalizePasteText turns a raw clipboard payload into editor-ready text:
// newlines are unified across platforms, NUL and stray control bytes are
// dropped, invalid UTF-8 is removed and leaked bracketed-paste markers are
// stripped. Trailing newlines are removed so a paste never submits the prompt
// on its own.
func NormalizePasteText(raw string) string {
	return normalizePasteText(raw, true)
}

// normalizePasteText is the shared sanitizer. Trailers are only trimmed for a
// complete payload: a burst split across reads must keep newlines that happen to
// land at a read boundary.
func normalizePasteText(raw string, trimTrailingNewlines bool) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	raw = strings.ReplaceAll(raw, "\x1b[200~", "")
	raw = strings.ReplaceAll(raw, "\x1b[201~", "")
	raw = strings.ToValidUTF8(raw, "")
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
	out := b.String()
	if trimTrailingNewlines {
		out = strings.TrimRight(out, "\n")
	}
	return out
}

// PasteLineCount reports how many lines normalized pasted text occupies.
func PasteLineCount(text string) int {
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

// Shortcut immunity for pasted text comes from two paths only:
//   - bracketed paste, which the TUI enables (\x1b[?2004h), so the terminal
//     wraps the payload and ParseKeys emits a single KeyPaste;
//   - LooksLikePasteBurst, a fallback for terminals that do not support
//     bracketed paste.
//
// The fallback deliberately only recognizes multi-byte, multi-line bursts. A
// short single-line paste (e.g. "ls\r", or any payload under 12 bytes) and a
// paste containing ESC bytes are indistinguishable from typing/escape
// sequences, so they still go through ParseKeys: their trailing newline can
// submit, and bytes matching shortcuts (0x03/0x0f/0x18) can act as keys. This
// is documented rather than guessed at, because treating ordinary fast typing
// as a paste would swallow real Enter presses.
//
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

// detectPasteBurst decides whether a raw read chunk should be inserted as one
// paste, and returns the incomplete trailing UTF-8 rune (if the read buffer cut
// a multi-byte character) so the caller can prepend it to the next read instead
// of corrupting it.
//
// leftover must be empty or an incomplete UTF-8 rune prefix left by a previous
// chunk. Any other leftover (for example a partial escape sequence) disables
// burst detection so ParseKeys can finish it.
func detectPasteBurst(combined, leftover []byte) (text string, partial []byte, ok bool) {
	if len(leftover) > 0 && !utf8PartialPrefix(leftover) {
		return "", nil, false
	}
	if !LooksLikePasteBurst(combined) {
		return "", nil, false
	}
	complete, partial := splitTrailingPartial(combined)
	text = normalizePasteText(string(complete), false)
	if text == "" {
		return "", nil, false
	}
	return text, partial, true
}

// utf8PartialPrefix reports whether data is a non-empty, so-far-valid prefix of
// a multi-byte UTF-8 rune (one to three bytes).
func utf8PartialPrefix(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	b := data[0]
	var want int
	switch {
	case b >= 0xC2 && b <= 0xDF:
		want = 2
	case b >= 0xE0 && b <= 0xEF:
		want = 3
	case b >= 0xF0 && b <= 0xF4:
		want = 4
	default:
		return false
	}
	if len(data) >= want {
		return false
	}
	for _, c := range data[1:] {
		if c&0xC0 != 0x80 {
			return false
		}
	}
	return true
}

// splitTrailingPartial separates a chunk into its complete UTF-8 prefix and an
// incomplete trailing rune. Invalid bytes anywhere else leave the chunk
// unsplit, so callers fall back to ParseKeys rather than guessing.
func splitTrailingPartial(data []byte) (complete, partial []byte) {
	if utf8.Valid(data) {
		return data, nil
	}
	i := len(data) - 1
	for i > 0 && !utf8.RuneStart(data[i]) {
		i--
	}
	if i == 0 || !utf8PartialPrefix(data[i:]) {
		return data, nil
	}
	return data[:i], data[i:]
}
