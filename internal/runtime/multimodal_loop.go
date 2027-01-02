package runtime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	fctx "github.com/Mirelth/Mirelth-Forge/internal/context"
	"github.com/Mirelth/Mirelth-Forge/internal/media"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// User-attached images for a vision+tools model are persisted as sidecar
// handles and injected into the native loop as a signed tool-image tool result.
// Synth's plain ChatMessage carries text only, while the protocol serializers
// already translate signed sidecar markers on tool-role messages into native
// image blocks (Anthropic tool_result image, Gemini/Vertex inlineData, OpenAI
// image frame). Reusing that bridge lets a pure-image turn stay in the native
// loop with full tool calling and token-budget history folding.
type userImageAttachment struct {
	Ref    config.ToolImageRef
	Marker string
}

type userImageAttachmentKey struct{}

func withUserImageAttachments(ctx context.Context, atts []userImageAttachment) context.Context {
	if len(atts) == 0 {
		return ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, userImageAttachmentKey{}, atts)
}

func userImageAttachmentsFromContext(ctx context.Context) []userImageAttachment {
	if ctx == nil {
		return nil
	}
	atts, _ := ctx.Value(userImageAttachmentKey{}).([]userImageAttachment)
	return atts
}

// withoutUserImageAttachments hides any inherited attachment context so a
// nested RunTurn (goal continuation or verifier rework) never re-injects the
// outer turn's sidecar images.
func withoutUserImageAttachments(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(userImageAttachmentsFromContext(ctx)) == 0 {
		return ctx
	}
	return context.WithValue(ctx, userImageAttachmentKey{}, []userImageAttachment(nil))
}

// multimodalLoopProvider injects the current turn's user image sidecars right
// before the provider request. It sits below promptGuard/handoff middleware so
// guard state and redline estimates are computed on the canonical conversation,
// and it forwards StreamTurn to the wrapped provider's NativeToolStreamer.
type multimodalLoopProvider struct {
	synth.Provider
}

func (p *multimodalLoopProvider) StreamTurn(ctx context.Context, req *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	if req != nil {
		if atts := userImageAttachmentsFromContext(ctx); len(atts) > 0 {
			cp := *req
			cp.Messages = injectUserImageAttachments(req.Messages, atts)
			req = &cp
		}
	}
	var inner synth.Provider
	if p != nil {
		inner = p.Provider
	}
	streamer := config.AsNativeToolStreamer(inner)
	if streamer == nil {
		return nil, fmt.Errorf("runtime: multimodal loop provider has no provider")
	}
	return streamer.StreamTurn(ctx, req)
}

// injectUserImageAttachments places a synthetic assistant tool call plus its
// tool result containing the signed image marker immediately after the current
// user turn. Keeping that anchor fixed preserves the prompt-cache prefix across
// native-loop rounds while the real assistant/tool messages append after it.
func injectUserImageAttachments(messages []synth.ChatMessage, atts []userImageAttachment) []synth.ChatMessage {
	if len(atts) == 0 {
		return messages
	}
	anchor := len(messages)
	for i, m := range messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role == "tool" || (role == "assistant" && len(m.ToolCalls) > 0) {
			anchor = i
			break
		}
	}
	injected := make([]synth.ChatMessage, 0, len(atts)*2)
	for i, att := range atts {
		id := fmt.Sprintf("forge-user-image-%d", i+1)
		args, _ := json.Marshal(map[string]any{"path": displayUserImagePath(att.Ref)})
		label := fmt.Sprintf("[user-attached-image: source=%s %dx%d mime=%s path=%s]",
			att.Ref.Source, att.Ref.Width, att.Ref.Height, att.Ref.MIME, displayUserImagePath(att.Ref))
		injected = append(injected,
			synth.ChatMessage{
				Role: "assistant",
				ToolCalls: []synth.FunctionCall{{
					ID:        id,
					Name:      "read_file",
					Arguments: string(args),
				}},
			},
			synth.ChatMessage{
				Role:       "tool",
				ToolCallID: id,
				Content:    label + "\n" + att.Marker,
			},
		)
	}
	out := make([]synth.ChatMessage, 0, len(messages)+len(injected))
	out = append(out, messages[:anchor]...)
	out = append(out, injected...)
	out = append(out, messages[anchor:]...)
	return out
}

func displayUserImagePath(ref config.ToolImageRef) string {
	if strings.TrimSpace(ref.OriginalPath) != "" {
		return ref.OriginalPath
	}
	return ref.Path
}

// prepareNativeMultimodalTurn converts the attached image parts into sidecar
// handles and annotates the user message. It reports false when the active
// model/provider cannot consume native image payloads or native loop is off, so
// the caller keeps the legacy runMultimodalTurn path.
func (e *Engine) prepareNativeMultimodalTurn(
	ctx context.Context,
	msg *synth.Message,
	imagePaths []string,
	refs []fctx.ResolvedRef,
) (context.Context, bool) {
	if e == nil || msg == nil {
		return ctx, false
	}
	if !e.supportsVisionToolLoop() || !e.shouldUseNativeLoop() {
		return ctx, false
	}
	atts := e.buildUserImageAttachments(*msg, imagePaths, refs)
	if len(atts) == 0 {
		return ctx, false
	}
	msg.Content = appendUserImageAttachmentNote(msg.Content, atts)
	msg.ContentParts = nil
	return withUserImageAttachments(ctx, atts), true
}

type userImageCandidate struct {
	abs  string
	data string
}

// userImageCandidates replays BuildUserMessage's image loading order and dedupe
// rules so each ContentPart maps to its exact original absolute path. The
// caller pairs a part's payload with the candidate path only when the base64
// data matches.
func (e *Engine) userImageCandidates(refs []fctx.ResolvedRef, imagePaths []string) []userImageCandidate {
	if e == nil {
		return nil
	}
	cwd := e.Cfg.Cwd
	seen := map[string]bool{}
	out := make([]userImageCandidate, 0, len(refs)+len(imagePaths))
	add := func(part synth.ContentPart, abs string) {
		if abs == "" || seen[abs] {
			return
		}
		seen[abs] = true
		out = append(out, userImageCandidate{abs: abs, data: part.Data})
	}
	for _, r := range refs {
		if r.Kind != "image" {
			continue
		}
		part, abs, err := fctx.LoadImagePart(cwd, r.Path, false)
		if err != nil {
			continue
		}
		add(part, abs)
	}
	for _, img := range imagePaths {
		part, abs, err := fctx.LoadImagePart(cwd, img, true)
		if err != nil {
			continue
		}
		add(part, abs)
	}
	return out
}

func (e *Engine) buildUserImageAttachments(msg synth.Message, imagePaths []string, refs []fctx.ResolvedRef) []userImageAttachment {
	if e == nil {
		return nil
	}
	candidates := e.userImageCandidates(refs, imagePaths)
	candIdx := 0

	out := make([]userImageAttachment, 0, len(msg.ContentParts))
	for _, p := range msg.ContentParts {
		if p.Type != string(synth.ContentTypeImageB64) {
			continue
		}
		orig := ""
		for j := candIdx; j < len(candidates); j++ {
			if candidates[j].data == p.Data {
				orig = candidates[j].abs
				candIdx = j + 1
				break
			}
		}
		if strings.TrimSpace(p.Data) == "" {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(p.Data)
		if err != nil {
			data, err = base64.RawStdEncoding.DecodeString(p.Data)
		}
		if err != nil || len(data) == 0 {
			continue
		}
		ref, ok := e.storeUserImageSidecar(data, p.MIME, orig)
		if !ok {
			continue
		}
		marker := config.FormatToolImageMarker(ref)
		if marker == "" {
			continue
		}
		out = append(out, userImageAttachment{Ref: ref, Marker: marker})
	}
	return out
}

func (e *Engine) storeUserImageSidecar(data []byte, mime, originalPath string) (config.ToolImageRef, bool) {
	if e == nil {
		return config.ToolImageRef{}, false
	}
	dataDir := strings.TrimSpace(e.Cfg.DataDir)
	if dataDir == "" || len(data) == 0 || len(data) > config.ToolImageMaxBytes() {
		return config.ToolImageRef{}, false
	}
	handle, sum, err := media.StoreImage(dataDir, data)
	if err != nil {
		return config.ToolImageRef{}, false
	}
	if strings.TrimSpace(mime) == "" {
		mime = http.DetectContentType(data)
	}
	width, height := 0, 0
	if cfg, _, derr := image.DecodeConfig(bytes.NewReader(data)); derr == nil {
		width, height = cfg.Width, cfg.Height
	}
	return config.ToolImageRef{
		Path:         handle,
		OriginalPath: originalPath,
		MIME:         mime,
		Width:        width,
		Height:       height,
		Source:       "user_attachment",
		Status:       "ready",
		Bytes:        len(data),
		SHA256:       sum,
	}, true
}

func appendUserImageAttachmentNote(content string, atts []userImageAttachment) string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(content, " \t\r\n"))
	if b.Len() > 0 {
		b.WriteString("\n\n")
	}
	b.WriteString("<attached-images>\n")
	for i, att := range atts {
		fmt.Fprintf(&b, "- #%d path=%s mime=%s size=%dx%d (delivered via tool image sidecar)\n",
			i+1, displayUserImagePath(att.Ref), att.Ref.MIME, att.Ref.Width, att.Ref.Height)
	}
	b.WriteString("</attached-images>")
	return b.String()
}
