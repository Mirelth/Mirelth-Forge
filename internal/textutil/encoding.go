package textutil

import (
	"fmt"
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

// HasUTF8BOM reports a UTF-8 byte-order mark.
func HasUTF8BOM(data []byte) bool {
	return len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF
}

// TextFormat captures how a text file is stored on disk so an edit can be
// written back with the same encoding and newline style.
type TextFormat struct {
	Encoding string // utf-8 | utf-8-bom | utf-16le | utf-16be | gbk | latin1
	CRLF     bool
}

// DetectTextFormat inspects raw file bytes for their encoding and newline style.
func DetectTextFormat(data []byte) TextFormat {
	f := TextFormat{Encoding: "utf-8"}
	decoded := DecodeTextBytes(data)
	if HasUTF8BOM(data) {
		f.Encoding = "utf-8-bom"
	} else {
		f.Encoding = decoded.Encoding
	}
	crlf := strings.Count(decoded.Text, "\r\n")
	f.CRLF = crlf > 0 && crlf == strings.Count(decoded.Text, "\n")
	return f
}

// Decode returns the UTF-8 text of data for editing.
func (f TextFormat) Decode(data []byte) string {
	return DecodeTextBytes(data).Text
}

// Encode writes text back in the detected format, restoring BOMs for
// utf-8-bom/utf-16. It fails only when the original encoding is unsupported or
// cannot represent text.
func (f TextFormat) Encode(text string) ([]byte, error) {
	switch f.Encoding {
	case "", "utf-8":
		return []byte(text), nil
	case "utf-8-bom":
		return append([]byte{0xEF, 0xBB, 0xBF}, []byte(text)...), nil
	case "utf-16le":
		return encodeUTF16(text, false), nil
	case "utf-16be":
		return encodeUTF16(text, true), nil
	case "gbk":
		out, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(text))
		if err != nil {
			return nil, fmt.Errorf("无法以 GBK 编码写回：%w", err)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("不支持的文本编码 %q", f.Encoding)
	}
}

func encodeUTF16(s string, bigEndian bool) []byte {
	units := utf16.Encode([]rune(s))
	bom := []byte{0xFF, 0xFE}
	if bigEndian {
		bom = []byte{0xFE, 0xFF}
	}
	out := make([]byte, 0, len(bom)+len(units)*2)
	out = append(out, bom...)
	for _, u := range units {
		if bigEndian {
			out = append(out, byte(u>>8), byte(u))
		} else {
			out = append(out, byte(u), byte(u>>8))
		}
	}
	return out
}

// NormalizeNewlines rewrites line endings to CRLF when crlf is true and to LF
// otherwise.
func NormalizeNewlines(text string, crlf bool) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if crlf {
		return strings.ReplaceAll(text, "\n", "\r\n")
	}
	return text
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
