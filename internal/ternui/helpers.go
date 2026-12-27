package ternui

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

const maxUndoSnapshots = 50

type draftSnap struct {
	text   []rune
	cursor int
}

// applyUTF16Edit replaces UTF-16 code-unit range [from, to) of draft with
// insert and clamps cursor to the resulting UTF-16 length. Returns the updated
// rune slice and rune cursor offset.
func applyUTF16Edit(draft []rune, from, to int, insert string, cursor int) ([]rune, int) {
	u16 := utf16.Encode(draft)
	n := len(u16)
	from = max(0, min(from, n))
	to = max(from, min(to, n))
	ins := utf16.Encode([]rune(insert))

	out16 := make([]uint16, 0, from+len(ins)+(n-to))
	out16 = append(out16, u16[:from]...)
	out16 = append(out16, ins...)
	out16 = append(out16, u16[to:]...)

	cursor = max(0, min(cursor, len(out16)))
	// Avoid splitting a surrogate pair when converting cursor to rune offset.
	if cursor > 0 && cursor < len(out16) && utf16.IsSurrogate(rune(out16[cursor-1])) && out16[cursor-1] <= 0xdbff {
		cursor++
	}
	runeCursor := len(utf16.Decode(out16[:cursor]))
	return utf16.Decode(out16), runeCursor
}

func mapThinkingToEffort(level config.ThinkingEffort) ui.EffortLevel {
	switch level {
	case config.ThinkingOff:
		return ui.EffortOff
	case config.ThinkingLow:
		return ui.EffortLow
	case config.ThinkingHigh:
		return ui.EffortHigh
	default:
		return ui.EffortMedium
	}
}

func nextThinkingEffort(level config.ThinkingEffort) config.ThinkingEffort {
	switch level {
	case config.ThinkingOff:
		return config.ThinkingLow
	case config.ThinkingLow:
		return config.ThinkingMedium
	case config.ThinkingMedium:
		return config.ThinkingHigh
	default:
		return config.ThinkingOff
	}
}

func parseHoldEvent(ev *tern.UnknownEvent) (key string, on bool, ok bool) {
	if ev == nil || ev.Type() != "hold" {
		return "", false, false
	}
	raw := ev.Raw()
	if len(raw) == 0 {
		return "", false, false
	}
	var payload struct {
		Key string `json:"key"`
		On  bool   `json:"on"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", false, false
	}
	return payload.Key, payload.On, true
}

// pastedItem is one completed OSC 5522 read payload.
type pastedItem struct {
	MIME  string
	Data  []byte
	Paths []string // populated for text/uri-list
	Text  string   // populated for text/plain
}

type pendingRead struct {
	mime string
	buf  bytes.Buffer
}

// clipboardDecoder tracks OSC 5522 paste events and chunked read replies
// following docs/src/protocol/input.md.
type clipboardDecoder struct {
	nextID int
	// offerPw holds the password from an in-flight paste event announcement.
	offerPw    string
	offerMimes []string
	// reads tracks active read requests by request id.
	reads map[string]*pendingRead
}

func newClipboardDecoder() *clipboardDecoder {
	return &clipboardDecoder{reads: map[string]*pendingRead{}}
}

// feed processes one tern.Clipboard packet (the bytes after "5522;").
// It returns an OSC 5522 escape sequence to write back (when requesting paste
// data) and any completed pastedItem.
func (d *clipboardDecoder) feed(pkt tern.Clipboard) (replySeq string, item *pastedItem) {
	head, body, hasBody := bytes.Cut(pkt, []byte(";"))
	meta := parseOSCParams(string(head))
	if meta["type"] != "read" {
		return "", nil
	}
	status := meta["status"]
	id := meta["id"]
	pwB64 := meta["pw"]
	mimeB64 := meta["mime"]

	// Paste event announcement from Tern (no id).
	if id == "" {
		switch status {
		case "OK":
			d.offerPw = pwB64
			d.offerMimes = nil
		case "DATA":
			if hasBody && d.offerPw != "" && decodeB64String(mimeB64) == "." {
				types := strings.Fields(decodeB64String(string(body)))
				d.offerMimes = append(d.offerMimes, types...)
			}
		case "DONE":
			pw := d.offerPw
			mimes := d.offerMimes
			d.offerPw = ""
			d.offerMimes = nil
			wanted := pickClipboardMIME(mimes)
			if pw != "" && wanted != "" {
				d.nextID++
				rid := fmt.Sprintf("frg%d", d.nextID)
				d.reads[rid] = &pendingRead{mime: wanted}
				nameB64 := base64.StdEncoding.EncodeToString([]byte("Forge"))
				wantB64 := base64.StdEncoding.EncodeToString([]byte(wanted))
				return fmt.Sprintf("\x1b]5522;type=read:id=%s:pw=%s:name=%s;%s\x1b\\", rid, pw, nameB64, wantB64), nil
			}
		}
		return "", nil
	}

	// Reply to our read request (keyed by id).
	pr, ok := d.reads[id]
	if !ok {
		return "", nil
	}
	switch status {
	case "OK":
		return "", nil
	case "DATA":
		if m := decodeB64String(mimeB64); m != "" {
			pr.mime = m
		}
		if hasBody && len(body) > 0 {
			if decoded, err := base64.StdEncoding.DecodeString(string(body)); err == nil {
				pr.buf.Write(decoded)
			}
		}
		return "", nil
	case "DONE":
		delete(d.reads, id)
		raw := pr.buf.Bytes()
		if len(raw) == 0 {
			return "", nil
		}
		it := &pastedItem{MIME: pr.mime, Data: raw}
		switch pr.mime {
		case "text/uri-list":
			it.Paths = parseURIList(string(raw))
		case "text/plain", "text/plain;charset=utf-8":
			it.Text = string(raw)
		}
		return "", it
	default:
		// EPERM or other error terminates this read.
		delete(d.reads, id)
		return "", nil
	}
}

func parseOSCParams(head string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(head, ":") {
		if k, v, ok := strings.Cut(part, "="); ok {
			out[k] = v
		}
	}
	return out
}

func decodeB64String(s string) string {
	if s == "" {
		return ""
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return ""
	}
	return string(b)
}

func pickClipboardMIME(mimes []string) string {
	prefs := []string{"image/png", "image/jpeg", "image/webp", "image/gif", "text/uri-list", "text/plain", "text/plain;charset=utf-8"}
	for _, want := range prefs {
		for _, have := range mimes {
			if strings.EqualFold(have, want) {
				return have
			}
		}
	}
	for _, have := range mimes {
		if strings.HasPrefix(strings.ToLower(have), "image/") {
			return have
		}
	}
	return ""
}

func parseURIList(raw string) []string {
	var paths []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(strings.ToLower(line), "file://") {
			u, err := url.Parse(line)
			if err != nil {
				continue
			}
			p := u.Path
			// Windows file:///C:/path -> C:/path
			if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
				p = p[1:]
			}
			paths = append(paths, filepath.FromSlash(p))
		} else if filepath.IsAbs(line) {
			paths = append(paths, line)
		}
	}
	return paths
}

func imageExtForMIME(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".png"
	}
}

func writeTempAttachment(data []byte, mime string) (string, error) {
	f, err := os.CreateTemp("", "forge-paste-*"+imageExtForMIME(mime))
	if err != nil {
		return "", err
	}
	name := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(name)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

func formatModeLabel(m config.Mode) string {
	switch m {
	case config.ModePlan:
		return "plan"
	case config.ModeAsk:
		return "ask"
	case config.ModeAuto:
		return "auto"
	default:
		return "build"
	}
}

func parseModelPickerLimit(s string) int {
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	return 40
}
