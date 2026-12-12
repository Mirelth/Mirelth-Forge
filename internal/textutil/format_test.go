package textutil

import (
	"strings"
	"testing"
)

func TestTextFormatRoundTripUTF16(t *testing.T) {
	src := "第一行\r\nsecond line\r\n"
	for _, name := range []string{"utf-16le", "utf-16be"} {
		raw, err := (TextFormat{Encoding: name}).Encode(src)
		if err != nil {
			t.Fatalf("%s encode: %v", name, err)
		}
		if !HasUTF16BOM(raw) {
			t.Fatalf("%s: missing BOM", name)
		}
		got := DetectTextFormat(raw)
		if got.Encoding != name || !got.CRLF {
			t.Fatalf("%s: detected %+v", name, got)
		}
		if got.Decode(raw) != src {
			t.Fatalf("%s: round trip = %q", name, got.Decode(raw))
		}
	}
}

func TestTextFormatRoundTripGBK(t *testing.T) {
	src := "订单总额：596.60\n"
	raw, err := (TextFormat{Encoding: "gbk"}).Encode(src)
	if err != nil {
		t.Fatal(err)
	}
	got := DetectTextFormat(raw)
	if got.Encoding != "gbk" || got.CRLF {
		t.Fatalf("detected %+v", got)
	}
	if got.Decode(raw) != src {
		t.Fatalf("round trip = %q", got.Decode(raw))
	}
}

func TestTextFormatUTF8BOM(t *testing.T) {
	raw := append([]byte{0xEF, 0xBB, 0xBF}, []byte("bom text\r\nline2")...)
	f := DetectTextFormat(raw)
	if f.Encoding != "utf-8-bom" || !f.CRLF {
		t.Fatalf("detected %+v", f)
	}
	if f.Decode(raw) != "bom text\r\nline2" {
		t.Fatalf("decode = %q", f.Decode(raw))
	}
	out, err := f.Encode("next\r\nline")
	if err != nil || !HasUTF8BOM(out) {
		t.Fatalf("encode kept BOM = %v, err=%v", HasUTF8BOM(out), err)
	}
}

func TestTextFormatUnknownBytesAreLatin1(t *testing.T) {
	raw := []byte("caf\x81")
	f := DetectTextFormat(raw)
	if f.Encoding != "latin1" {
		t.Fatalf("encoding = %q", f.Encoding)
	}
	if _, err := f.Encode("x"); err == nil {
		t.Fatal("expected encode error for latin1")
	}
}

func TestTextFormatPlainUTF8(t *testing.T) {
	raw := []byte("plain\nlines\n")
	f := DetectTextFormat(raw)
	if f.Encoding != "utf-8" || f.CRLF {
		t.Fatalf("detected %+v", f)
	}
	out, err := f.Encode("a\nb")
	if err != nil || string(out) != "a\nb" {
		t.Fatalf("encode = %q err=%v", out, err)
	}
}

func TestNormalizeNewlines(t *testing.T) {
	in := "a\r\nb\nc"
	if got := NormalizeNewlines(in, true); got != "a\r\nb\r\nc" {
		t.Fatalf("crlf = %q", got)
	}
	if got := NormalizeNewlines(in, false); got != "a\nb\nc" {
		t.Fatalf("lf = %q", got)
	}
	if strings.ContainsRune(NormalizeNewlines("\r\n", true), '\r') != true {
		t.Fatal("crlf normalization dropped CR")
	}
}
