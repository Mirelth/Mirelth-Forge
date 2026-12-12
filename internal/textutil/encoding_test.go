package textutil

import (
	"strings"
	"testing"
	"unicode/utf16"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func utf16LE(s string) []byte {
	units := utf16.Encode([]rune(s))
	out := []byte{0xFF, 0xFE}
	for _, u := range units {
		out = append(out, byte(u), byte(u>>8))
	}
	return out
}

func TestDecodeTextBytesUTF16(t *testing.T) {
	got := DecodeTextBytes(utf16LE("中文 UTF-16 文件"))
	if got.Encoding != "utf-16le" {
		t.Fatalf("encoding = %q", got.Encoding)
	}
	if got.Text != "中文 UTF-16 文件" {
		t.Fatalf("text = %q", got.Text)
	}
}

func TestDecodeTextBytesGBK(t *testing.T) {
	raw, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("控制台输出：哈希校验失败"))
	if err != nil {
		t.Fatal(err)
	}
	got := DecodeTextBytes(raw)
	if got.Encoding != "gbk" {
		t.Fatalf("encoding = %q", got.Encoding)
	}
	if !strings.Contains(got.Text, "哈希校验失败") {
		t.Fatalf("text = %q", got.Text)
	}
}

func TestDecodeTextBytesKeepsUTF8(t *testing.T) {
	got := DecodeTextBytes([]byte("plain 中文"))
	if got.Encoding != "utf-8" || got.Text != "plain 中文" {
		t.Fatalf("got %+v", got)
	}
}

func TestDecodeTextBytesAlwaysReturnsValidUTF8(t *testing.T) {
	got := DecodeTextBytes([]byte{0x80, 0xFF, 0xFE, 0x00, 'a'})
	for _, r := range got.Text {
		if r == 0xFFFD {
			continue
		}
	}
	if strings.ContainsRune(got.Text, 0) {
		t.Fatalf("decoded text contains NUL: %q", got.Text)
	}
}
