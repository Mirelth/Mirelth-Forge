package synthcompat

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"

	v9llm "github.com/Mirelth/Mirelth-Synth/v9/synth/pkg/llm"
)

// ErrUnsupportedMultimodalProvider indicates a provider cannot satisfy MultimodalProvider.
var ErrUnsupportedMultimodalProvider = errors.New("unsupported multimodal provider type")

// ContentType identifies the kind of multimodal content part.
type ContentType string

const (
	ContentTypeText     ContentType = "text"
	ContentTypeImageURL ContentType = "image_url"
	ContentTypeImageB64 ContentType = "image_b64"
	ContentTypeAudio    ContentType = "audio"
	ContentTypeVideo    ContentType = "video"
)

// ContentPart mirrors Synth v9's internal multimodal.ContentPart struct layout.
type ContentPart struct {
	Type   string `json:"type"`
	Text   string `json:"text,omitempty"`
	URL    string `json:"url,omitempty"`
	Data   string `json:"data,omitempty"`
	MIME   string `json:"mime,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func copyPartToReflect(dst reflect.Value, p ContentPart) {
	dst.FieldByName("Type").SetString(p.Type)
	dst.FieldByName("Text").SetString(p.Text)
	dst.FieldByName("URL").SetString(p.URL)
	dst.FieldByName("Data").SetString(p.Data)
	dst.FieldByName("MIME").SetString(p.MIME)
	dst.FieldByName("Detail").SetString(p.Detail)
}

// SetMessageContentParts assigns parts into msg.ContentParts using reflection
// because Synth v9 does not export the multimodal.ContentPart type name.
func SetMessageContentParts(msg *Message, parts []ContentPart) {
	if msg == nil {
		return
	}
	field := reflect.ValueOf(msg).Elem().FieldByName("ContentParts")
	if len(parts) == 0 {
		field.Set(reflect.Zero(field.Type()))
		return
	}
	slice := reflect.MakeSlice(field.Type(), len(parts), len(parts))
	for i, p := range parts {
		copyPartToReflect(slice.Index(i), p)
	}
	field.Set(slice)
}

// PrependMessageContentPart prepends part onto msg.ContentParts.
func PrependMessageContentPart(msg *Message, part ContentPart) {
	if msg == nil {
		return
	}
	field := reflect.ValueOf(msg).Elem().FieldByName("ContentParts")
	n := field.Len()
	slice := reflect.MakeSlice(field.Type(), n+1, n+1)
	copyPartToReflect(slice.Index(0), part)
	reflect.Copy(slice.Slice(1, n+1), field)
	field.Set(slice)
}

// MultimodalCapability is a bitmask of supported multimodal input types.
type MultimodalCapability int

const (
	CapText MultimodalCapability = 1 << iota
	CapVision
	CapAudio
	CapVideo
)

// HasCapability reports whether c includes cap.
func (c MultimodalCapability) HasCapability(cap MultimodalCapability) bool {
	return c&cap != 0
}

// ModelInfoExt extends ModelInfo with multimodal capability flags.
type ModelInfoExt struct {
	ModelInfo
	SupportsVision bool `json:"supports_vision"`
	SupportsAudio  bool `json:"supports_audio"`
	SupportsVideo  bool `json:"supports_video"`
}

// MultimodalProvider extends Provider with multimodal completion and streaming.
type MultimodalProvider interface {
	Provider
	CompleteMultimodal(ctx context.Context, req *CompletionRequestExt) (*CompletionResponse, error)
	StreamMultimodal(ctx context.Context, req *CompletionRequestExt) (<-chan Chunk, error)
	Capabilities() MultimodalCapability
	ModelInfoExt() ModelInfoExt
}

type multimodalCompleter interface {
	CompleteMultimodal(ctx context.Context, req *CompletionRequestExt) (*CompletionResponse, error)
}

type multimodalStreamer interface {
	StreamMultimodal(ctx context.Context, req *CompletionRequestExt) (<-chan Chunk, error)
}

type multimodalAdapter struct {
	provider Provider
	comp     multimodalCompleter
	stream   multimodalStreamer
	caps     MultimodalCapability
	infoExt  ModelInfoExt
}

func (a *multimodalAdapter) Complete(ctx context.Context, req *CompletionRequest) (*CompletionResponse, error) {
	return a.provider.Complete(ctx, req)
}

func (a *multimodalAdapter) Stream(ctx context.Context, req *CompletionRequest) (<-chan Chunk, error) {
	return a.provider.Stream(ctx, req)
}

func (a *multimodalAdapter) CallTools(ctx context.Context, req *ToolCallRequest) (*ToolCallResponse, error) {
	return a.provider.CallTools(ctx, req)
}

func (a *multimodalAdapter) Info() ModelInfo {
	return a.provider.Info()
}

func (a *multimodalAdapter) CompleteMultimodal(ctx context.Context, req *CompletionRequestExt) (*CompletionResponse, error) {
	return a.comp.CompleteMultimodal(ctx, req)
}

func (a *multimodalAdapter) StreamMultimodal(ctx context.Context, req *CompletionRequestExt) (<-chan Chunk, error) {
	if a.stream == nil {
		return nil, ErrUnsupportedMultimodalProvider
	}
	return a.stream.StreamMultimodal(ctx, req)
}

func (a *multimodalAdapter) Capabilities() MultimodalCapability {
	return a.caps
}

func (a *multimodalAdapter) ModelInfoExt() ModelInfoExt {
	return a.infoExt
}

func extractModelInfoExt(raw any, base ModelInfo) ModelInfoExt {
	out := ModelInfoExt{ModelInfo: base}
	rv := reflect.ValueOf(raw)
	m := rv.MethodByName("InfoExt")
	if !m.IsValid() {
		return out
	}
	res := m.Call(nil)
	if len(res) != 1 || res[0].Kind() != reflect.Struct {
		return out
	}
	s := res[0]
	if f := s.FieldByName("SupportsVision"); f.IsValid() && f.Kind() == reflect.Bool {
		out.SupportsVision = f.Bool()
	}
	if f := s.FieldByName("SupportsAudio"); f.IsValid() && f.Kind() == reflect.Bool {
		out.SupportsAudio = f.Bool()
	}
	if f := s.FieldByName("SupportsVideo"); f.IsValid() && f.Kind() == reflect.Bool {
		out.SupportsVideo = f.Bool()
	}
	return out
}

func capsFromInfoExt(info ModelInfoExt) MultimodalCapability {
	caps := CapText
	if info.SupportsVision {
		caps |= CapVision
	}
	if info.SupportsAudio {
		caps |= CapAudio
	}
	if info.SupportsVideo {
		caps |= CapVideo
	}
	return caps
}

// NewMultimodalProvider constructs a unified MultimodalProvider using Synth v9's
// OpenAI, Anthropic, or Gemini multimodal provider implementations.
func NewMultimodalProvider(cfg Config) (MultimodalProvider, error) {
	var raw any
	var err error
	switch detectMultimodalProviderType(cfg) {
	case "anthropic":
		raw, err = v9llm.NewAnthropicVisionProvider(cfg)
	case "gemini":
		raw, err = v9llm.NewGeminiMultimodalProvider(cfg)
	default:
		raw, err = v9llm.NewOpenAIMultimodalProvider(cfg)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create multimodal provider: %w", err)
	}
	p, ok := raw.(Provider)
	if !ok {
		return nil, ErrUnsupportedMultimodalProvider
	}
	comp, ok := raw.(multimodalCompleter)
	if !ok {
		return nil, ErrUnsupportedMultimodalProvider
	}
	stream, _ := raw.(multimodalStreamer)
	infoExt := extractModelInfoExt(raw, p.Info())
	return &multimodalAdapter{
		provider: p,
		comp:     comp,
		stream:   stream,
		caps:     capsFromInfoExt(infoExt),
		infoExt:  infoExt,
	}, nil
}

func detectMultimodalProviderType(cfg Config) string {
	lowerBaseURL := strings.ToLower(cfg.BaseURL)
	lowerModel := strings.ToLower(cfg.Model)
	if strings.Contains(lowerBaseURL, "anthropic") || strings.HasPrefix(lowerModel, "claude") {
		return "anthropic"
	}
	if strings.Contains(lowerBaseURL, "gemini") || strings.HasPrefix(lowerModel, "gemini") ||
		strings.Contains(lowerBaseURL, "generativelanguage") {
		return "gemini"
	}
	if strings.Contains(lowerBaseURL, "openai") || strings.HasPrefix(lowerModel, "gpt-4o") ||
		strings.HasPrefix(lowerModel, "gpt-4-turbo") {
		return "openai"
	}
	return "openai"
}
