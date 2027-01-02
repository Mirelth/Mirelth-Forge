package runtime

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestP17ImageSlidingWindowProjectionKeepsLatestTwo(t *testing.T) {
	t.Setenv("FORGE_OBS_MASK", "0")
	t.Setenv("FORGE_TOOL_IMAGE_WINDOW", "")
	msgs := []synth.ChatMessage{
		{Role: "system", Content: "static prefix"},
		{Role: "user", Content: "watch the screen"},
	}
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("shot-%02d", i)
		ref := config.ToolImageRef{
			Path:         fmt.Sprintf("/tmp/shot-%02d.png", i),
			OriginalPath: fmt.Sprintf("/tmp/shot-%02d.png", i),
			MIME:         "image/png",
			Width:        1920,
			Height:       1080,
			Source:       "computer_screenshot",
			Status:       "ready",
		}
		msgs = append(msgs,
			synth.ChatMessage{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: id, Name: "computer_screenshot", Arguments: `{}`}}},
			synth.ChatMessage{Role: "tool", ToolCallID: id, Content: "[screenshot] shot\n" + config.FormatToolImageMarker(ref)},
		)
	}
	state := newPromptGuardState(64)
	state.reset(64)
	projected := state.prepare(msgs)

	images := 0
	folded := 0
	var lastPaths []string
	for _, m := range projected {
		if m.Role != "tool" {
			continue
		}
		if config.ToolMessageHasImages(m.Content) {
			images++
			_, refs := config.SplitToolImageContent(m.Content)
			for _, r := range refs {
				lastPaths = append(lastPaths, r.OriginalPath)
			}
		}
		folded += strings.Count(m.Content, "tool-image folded")
	}
	if images != 2 || len(lastPaths) != 2 {
		t.Fatalf("projected images = %d (%v), want latest 2", images, lastPaths)
	}
	if folded != 8 {
		t.Fatalf("projected folded summaries = %d, want 8", folded)
	}
	if lastPaths[0] != "/tmp/shot-09.png" || lastPaths[1] != "/tmp/shot-10.png" {
		t.Fatalf("kept paths = %v, want shot-09/shot-10", lastPaths)
	}
	// Folded summary carries resolution/path/status.
	if !strings.Contains(projected[3].Content, "1920x1080") ||
		!strings.Contains(projected[3].Content, "/tmp/shot-01.png") ||
		!strings.Contains(projected[3].Content, "status=ready") {
		t.Fatalf("first folded summary = %q", projected[3].Content)
	}
	// Source conversation untouched.
	if !config.ToolMessageHasImages(msgs[3].Content) {
		t.Fatal("projection mutated source conversation")
	}
	// Repeated projection stays byte-stable for prompt caching.
	again := state.prepare(msgs)
	for i := range projected {
		if projected[i].Role != again[i].Role || projected[i].Content != again[i].Content {
			t.Fatalf("projection not stable at index %d: %q vs %q", i, projected[i].Content, again[i].Content)
		}
	}

	t.Setenv("FORGE_TOOL_IMAGE_WINDOW", "1")
	state2 := newPromptGuardState(64)
	state2.reset(64)
	projected2 := state2.prepare(msgs)
	imgs2 := 0
	for _, m := range projected2 {
		if m.Role == "tool" && config.ToolMessageHasImages(m.Content) {
			imgs2++
		}
	}
	if imgs2 != 1 {
		t.Fatalf("window=1 images = %d, want 1", imgs2)
	}
}
