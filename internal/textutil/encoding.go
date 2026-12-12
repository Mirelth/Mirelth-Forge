package textutil

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// Encoding describes how a byte slice was decoded so callers can surface it.
type DecodedText struct {
	Text     string
	Encoding string // utf-8 | utf-16le | utf-16be | gbk | latin1 | binary
}

// DecodeTextBytes turns arbitrary text bytes into valid UTF-8. Windows consoles
// emit the OEM/ANSI code page (GBK on zh-CN), and Windows editors emit UTF-16,
// so a naive string(b) corrupts tool output and file reads.
func DecodeTextBytes(data []byte) DecodedText {
	if len(data) == 0 {
		return DecodedText{Text: "", Encoding: "utf-8"}
	}
	if strings.HasPrefix(string(data), "\ufeff") {
		return DecodedText{Text: strings.TrimPrefix(string(data), "\ufeff"), Encoding: "utf-8"}
	}
	if len(data) >= 2 {
		switch {
		case data[0] == 0xFF && data[1] == 0xFE:
			return DecodedText{Text: decodeUTF16(data[2:], false), Encoding: "utf-16le"}
		case data[0] == 0xFE && data[1] == 0xFF:
			return DecodedText{Text: decodeUTF16(data[2:], true), Encoding: "utf-16be"}
		}
	}
	if utf8.Valid(data) {
		return DecodedText{Text: string(data), Encoding: "utf-8"}
	}
	if decoded, ok := decodeGBK(data); ok {
		return DecodedText{Text: decoded, Encoding: "gbk"}
	}
	// Last resort: replace invalid bytes and drop NUL so JSON/terminal output
	// stays valid (a NUL here means the bytes were not text we understand).
	fallback := strings.ReplaceAll(strings.ToValidUTF8(string(data), "\uFFFD"), "\x00", "")
	return DecodedText{Text: fallback, Encoding: "latin1"}
}

// DecodeConsoleOutput decodes subprocess output. It never treats NUL bytes as a
// reason to fail: some Windows tools pad or use UTF-16.
func DecodeConsoleOutput(data []byte) string {
	return DecodeTextBytes(data).Text
}

// HasUTF16BOM reports a UTF-16 byte-order mark.
func HasUTF16BOM(data []byte) bool {
	return len(data) >= 2 && ((data[0] == 0xFF && data[1] == 0xFE) || (data[0] == 0xFE && data[1] == 0xFF))
}

func decodeUTF16(b []byte, bigEndian bool) string {
	if len(b)%2 == 1 {
		b = b[:len(b)-1]
	}
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			units = append(units, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			units = append(units, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return strings.ToValidUTF8(string(utf16.Decode(units)), "\uFFFD")
}

// decodeGBK tries the Chinese Windows code page. The decoder is lenient, so a
// high replacement-character ratio means the bytes were not GBK after all.
func decodeGBK(data []byte) (string, bool) {
	out, err := simplifiedchinese.GBK.NewDecoder().Bytes(data)
	if err != nil {
		return "", false
	}
	s := string(out)
	runes := []rune(s)
	if len(runes) == 0 {
		return "", false
	}
	if strings.Count(s, "\uFFFD")*8 > len(runes) {
		return "", false
	}
	return strings.ToValidUTF8(s, "\uFFFD"), true
}
