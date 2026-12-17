package config

import (
	"strings"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// openAIMessagesWithToolImages renders OpenAI wire messages with the same
// reasoning replay semantics as openAIMessagesWithReasoning, and additionally
// serializes tool image markers.
//
// OpenAI's chat-completions API rejects image content parts inside a "tool"
// message on most gateways, so the default shape emits a synthetic user image
// frame after the contiguous tool-result block (never between parallel tool
// results, which gateways reject with 400). Setting FORGE_TOOL_IMAGE_OPENAI=direct
// (or FORGE_TOOL_IMAGE_DIRECT=1) emits image parts inline on the tool message
// instead for gateways that accept it.
func openAIMessagesWithToolImages(msgs []synth.ChatMessage, lookup func(string, []synth.FunctionCall) string) []map[string]any {
	msgs = ProjectToolImageWindow(msgs)
	lastUser := -1
	for i, m := range msgs {
		if m.Role == "user" {
			lastUser = i
		}
	}
	direct := ToolImageDirectOpenAI()
	out := make([]map[string]any, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		switch m.Role {
		case "tool":
			var frames []map[string]any
			for i < len(msgs) && msgs[i].Role == "tool" {
				tm := msgs[i]
				clean, payloads, _ := ToolMessageWireContent(tm.Content)
				if direct && len(payloads) > 0 {
					parts := make([]map[string]any, 0, len(payloads)+1)
					if strings.TrimSpace(clean) != "" {
						parts = append(parts, map[string]any{"type": "text", "text": clean})
					}
					for _, payload := range payloads {
						parts = append(parts, openAIToolImagePart(payload))
					}
					out = append(out, map[string]any{
						"role":         "tool",
						"tool_call_id": tm.ToolCallID,
						"content":      parts,
					})
				} else {
					out = append(out, map[string]any{
						"role":         "tool",
						"tool_call_id": tm.ToolCallID,
						"content":      clean,
					})
					for _, payload := range payloads {
						frames = append(frames, openAISyntheticImageFrame(payload))
					}
				}
				i++
			}
			i--
			out = append(out, frames...)
		case "assistant":
			msg := map[string]any{"role": "assistant", "content": m.Content}
			if len(m.ToolCalls) > 0 {
				calls := make([]map[string]any, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					args := tc.Arguments
					if strings.TrimSpace(args) == "" {
						args = "{}"
					}
					calls = append(calls, map[string]any{
						"id":   tc.ID,
						"type": "function",
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": args,
						},
					})
				}
				msg["tool_calls"] = calls
				if lookup != nil && i > lastUser {
					if r := lookup(m.Content, m.ToolCalls); r != "" {
						msg["reasoning_content"] = r
					}
				}
			}
			out = append(out, msg)
		case "system":
			out = append(out, map[string]any{"role": "system", "content": m.Content})
		default:
			out = append(out, map[string]any{"role": "user", "content": m.Content})
		}
	}
	return out
}

func openAIToolImagePart(payload ToolImagePayload) map[string]any {
	return map[string]any{
		"type": "image_url",
		"image_url": map[string]any{
			"url": ToolImageDataURL(payload),
		},
	}
}

func openAISyntheticImageFrame(payload ToolImagePayload) map[string]any {
	return map[string]any{
		"role": "user",
		"content": []map[string]any{
			{"type": "text", "text": ToolImageFrameLabel(payload)},
			openAIToolImagePart(payload),
		},
	}
}
