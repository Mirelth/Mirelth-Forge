package config

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// Tool image sidecar markers.
//
// Synth's agent loop only carries text in ChatMessage.Content when a tool result
// becomes part of the conversation, so a tool that produced an image attaches a
// signed, self-describing marker to its text result. Protocol serializers parse
// the marker, load the image handle from disk and emit the native wire shape
// (Anthropic tool_result image block, Gemini/Vertex inlineData, OpenAI synthetic
// user image frame).
//
// Markers are HMAC-signed with a per-process key: screenshots/web pages/read
// files can contain untrusted text, and an unsigned marker would let external
// content smuggle arbitrary local files into the model request.
const (
	toolImageMarkerOpen  = "[forge-tool-image:"
	toolImageMarkerClose = "]"

	toolImageWindowDefault = 2
	toolImageWindowMax     = 2
	toolImageMaxBytes      = 12 << 20
)

// ToolImageMaxBytes returns the maximum image handle size accepted by the
// protocol serializers (and enforced by the tool-side bridge before a handle is
// reported as ready).
func ToolImageMaxBytes() int { return toolImageMaxBytes }

// ToolImageRef describes one tool-produced image handle.
type ToolImageRef struct {
	Path         string `json:"path"`
	OriginalPath string `json:"originalPath,omitempty"`
	MIME         string `json:"mime"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	Source       string `json:"source"`
	Status       string `json:"status"`
	Bytes        int    `json:"bytes,omitempty"`
	SHA256       string `json:"sha256,omitempty"`
}

// ToolImagePayload is a marker resolved into bytes ready for wire encoding.
type ToolImagePayload struct {
	Ref    ToolImageRef
	MIME   string
	Base64 string
}

var toolImageMarkerKey = initToolImageMarkerKey()

func initToolImageMarkerKey() []byte {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err == nil {
		return key
	}
	// crypto/rand failure is practically impossible; fall back to a fixed digest
	// so the marker remains process-consistent rather than silently unsigned.
	sum := sha256.Sum256([]byte("forge-tool-image-marker-fallback-key"))
	return sum[:]
}

func toolImageMarkerMAC(payload string) string {
	mac := hmac.New(sha256.New, toolImageMarkerKey)
	_, _ = mac.Write([]byte("forge-tool-image:"))
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// FormatToolImageMarker encodes and signs a tool image reference.
func FormatToolImageMarker(ref ToolImageRef) string {
	raw, err := json.Marshal(ref)
	if err != nil {
		return ""
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return toolImageMarkerOpen + payload + ":" + toolImageMarkerMAC(payload) + toolImageMarkerClose
}

func parseToolImageMarker(token string) (ToolImageRef, bool) {
	if !strings.HasPrefix(token, toolImageMarkerOpen) || !strings.HasSuffix(token, toolImageMarkerClose) {
		return ToolImageRef{}, false
	}
	body := strings.TrimSuffix(strings.TrimPrefix(token, toolImageMarkerOpen), toolImageMarkerClose)
	idx := strings.LastIndexByte(body, ':')
	if idx <= 0 || idx >= len(body)-1 {
		return ToolImageRef{}, false
	}
	payload, sig := body[:idx], body[idx+1:]
	if !hmac.Equal([]byte(strings.ToLower(sig)), []byte(toolImageMarkerMAC(payload))) {
		return ToolImageRef{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return ToolImageRef{}, false
	}
	var ref ToolImageRef
	if err := json.Unmarshal(raw, &ref); err != nil || strings.TrimSpace(ref.Path) == "" {
		return ToolImageRef{}, false
	}
	if strings.TrimSpace(ref.MIME) == "" {
		ref.MIME = mimeFromPath(ref.Path)
	}
	return ref, true
}

type toolImageHit struct {
	start, end int
	ref        ToolImageRef
}

func scanToolImageMarkers(content string) []toolImageHit {
	if !strings.Contains(content, toolImageMarkerOpen) {
		return nil
	}
	var hits []toolImageHit
	rest := content
	offset := 0
	for {
		idx := strings.Index(rest, toolImageMarkerOpen)
		if idx < 0 {
			break
		}
		endRel := strings.Index(rest[idx:], toolImageMarkerClose)
		if endRel < 0 {
			break
		}
		end := idx + endRel + len(toolImageMarkerClose)
		if ref, ok := parseToolImageMarker(rest[idx:end]); ok {
			hits = append(hits, toolImageHit{start: offset + idx, end: offset + end, ref: ref})
		}
		offset += end
		rest = rest[end:]
	}
	return hits
}

// SplitToolImageContent removes valid image markers from text and returns the
// references they carried in order. Invalid (forged) markers are left untouched.
func SplitToolImageContent(content string) (string, []ToolImageRef) {
	hits := scanToolImageMarkers(content)
	if len(hits) == 0 {
		return content, nil
	}
	var b strings.Builder
	prev := 0
	refs := make([]ToolImageRef, 0, len(hits))
	for _, h := range hits {
		b.WriteString(content[prev:h.start])
		prev = h.end
		refs = append(refs, h.ref)
	}
	b.WriteString(content[prev:])
	clean := strings.TrimRight(b.String(), " \t\r\n")
	return clean, refs
}

// FoldedToolImageSummary is the text left behind when an older image payload
// falls out of the sliding window.
func FoldedToolImageSummary(ref ToolImageRef) string {
	path := ref.OriginalPath
	if strings.TrimSpace(path) == "" {
		path = ref.Path
	}
	status := strings.TrimSpace(ref.Status)
	if status == "" {
		status = "ready"
	}
	source := strings.TrimSpace(ref.Source)
	if source == "" {
		source = "tool"
	}
	return fmt.Sprintf("[tool-image folded: source=%s %dx%d path=%s status=%s]", source, ref.Width, ref.Height, path, status)
}

// ToolImageWindowSize returns how many native image payloads stay in the
// conversation. Older images fold to text summaries (default 2, range 1-2).
func ToolImageWindowSize() int {
	n := toolImageWindowDefault
	if raw := strings.TrimSpace(os.Getenv("FORGE_TOOL_IMAGE_WINDOW")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 1 {
			n = parsed
		}
	}
	if n > toolImageWindowMax {
		n = toolImageWindowMax
	}
	if n < 1 {
		n = 1
	}
	return n
}

// ProjectToolImageWindow is the P1-1-compatible projection: it returns a
// non-destructive copy of messages where all but the latest window's tool
// images are replaced by resolution/path/status text summaries.
func ProjectToolImageWindow(messages []synth.ChatMessage) []synth.ChatMessage {
	keep := ToolImageWindowSize()
	total := 0
	for _, m := range messages {
		if !isToolMessageRole(m.Role) {
			continue
		}
		total += len(scanToolImageMarkers(m.Content))
	}
	if total <= keep {
		return messages
	}
	foldRemaining := total - keep
	var out []synth.ChatMessage
	for i, m := range messages {
		if !isToolMessageRole(m.Role) {
			continue
		}
		hits := scanToolImageMarkers(m.Content)
		if len(hits) == 0 {
			continue
		}
		var b strings.Builder
		prev := 0
		changed := false
		for _, h := range hits {
			b.WriteString(m.Content[prev:h.start])
			if foldRemaining > 0 {
				b.WriteString(FoldedToolImageSummary(h.ref))
				foldRemaining--
				changed = true
			} else {
				b.WriteString(m.Content[h.start:h.end])
			}
			prev = h.end
		}
		b.WriteString(m.Content[prev:])
		if changed {
			if out == nil {
				out = make([]synth.ChatMessage, len(messages))
				copy(out, messages)
			}
			out[i].Content = b.String()
		}
	}
	if out == nil {
		return messages
	}
	return out
}

func isToolMessageRole(role string) bool {
	return strings.EqualFold(strings.TrimSpace(role), "tool")
}

// ToolMessageHasImages reports whether content carries at least one valid
// signed image marker.
func ToolMessageHasImages(content string) bool {
	return len(scanToolImageMarkers(content)) > 0
}

// MessagesHaveToolImages reports whether any message carries a tool image.
func MessagesHaveToolImages(messages []synth.ChatMessage) bool {
	for _, m := range messages {
		if isToolMessageRole(m.Role) && ToolMessageHasImages(m.Content) {
			return true
		}
	}
	return false
}

// ToolMessageWireContent splits markers and resolves kept images into base64
// payloads. Images that can no longer be read are replaced by a short note so
// the model knows the image was expected but unavailable.
func ToolMessageWireContent(content string) (clean string, payloads []ToolImagePayload, notes []string) {
	clean, refs := SplitToolImageContent(content)
	for _, ref := range refs {
		payload, err := loadToolImagePayload(ref)
		if err != nil {
			notes = append(notes, fmt.Sprintf("[tool image unavailable: path=%s status=unavailable error=%s]", displayToolImagePath(ref), err.Error()))
			continue
		}
		payloads = append(payloads, payload)
	}
	if len(notes) > 0 {
		if strings.TrimSpace(clean) != "" {
			clean = clean + "\n" + strings.Join(notes, "\n")
		} else {
			clean = strings.Join(notes, "\n")
		}
	}
	return clean, payloads, notes
}

func displayToolImagePath(ref ToolImageRef) string {
	if strings.TrimSpace(ref.OriginalPath) != "" {
		return ref.OriginalPath
	}
	return ref.Path
}

func loadToolImagePayload(ref ToolImageRef) (ToolImagePayload, error) {
	path := strings.TrimSpace(ref.Path)
	if path == "" {
		return ToolImagePayload{}, fmt.Errorf("empty image handle")
	}
	info, err := os.Stat(path)
	if err != nil {
		return ToolImagePayload{}, err
	}
	if info.IsDir() {
		return ToolImagePayload{}, fmt.Errorf("image handle is a directory")
	}
	if info.Size() > toolImageMaxBytes {
		return ToolImagePayload{}, fmt.Errorf("image exceeds %d bytes", toolImageMaxBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ToolImagePayload{}, err
	}
	if len(data) == 0 {
		return ToolImagePayload{}, fmt.Errorf("empty image file")
	}
	mime := strings.TrimSpace(ref.MIME)
	if mime == "" {
		mime = mimeFromPath(path)
	}
	return ToolImagePayload{
		Ref:    ref,
		MIME:   mime,
		Base64: base64.StdEncoding.EncodeToString(data),
	}, nil
}

func mimeFromPath(path string) string {
	switch strings.ToLower(filepathExt(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	return "application/octet-stream"
}

func filepathExt(path string) string {
	// filepath.Ext without pulling the whole path semantics into callers.
	for i := len(path) - 1; i >= 0; i-- {
		switch path[i] {
		case '.':
			return path[i:]
		case '/', '\\':
			return ""
		}
	}
	return ""
}

// MainModelSupportsVision reports whether the configured main model can receive
// image payloads directly. Only provider protocols whose serializer consumes
// tool image markers qualify (Anthropic, Gemini, Vertex, Azure and the
// OpenAI-compatible classes, including unknown/custom endpoints). Demo/mock/
// ollama and providers without a marker serializer (Bedrock, Cohere) run
// without direct image payloads and always degrade to AnalyzeImage.
func MainModelSupportsVision(cfg Config) bool {
	if strings.TrimSpace(cfg.Model) == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Provider)) {
	case "demo", "mock", "ollama", "bedrock", "cohere":
		return false
	}
	return ModelSupports(cfg.Model, "vision")
}

// ToolImageDirectOpenAI reports whether OpenAI-compatible tool messages should
// carry image content parts inline instead of a synthetic user frame.
func ToolImageDirectOpenAI() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_TOOL_IMAGE_OPENAI"))) {
	case "direct", "inline":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_TOOL_IMAGE_DIRECT"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// OpenAI synthetic frame text describing the attached image.
func ToolImageFrameLabel(payload ToolImagePayload) string {
	return fmt.Sprintf("[tool image attached: source=%s %dx%d path=%s]",
		payload.Ref.Source, payload.Ref.Width, payload.Ref.Height, displayToolImagePath(payload.Ref))
}

// OpenAI image_url data URL for a payload.
func ToolImageDataURL(payload ToolImagePayload) string {
	mime := payload.MIME
	if mime == "" {
		mime = "image/png"
	}
	return "data:" + mime + ";base64," + payload.Base64
}
