package runtime

import (
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// projectToolImages applies the P1-7 image sliding window on top of the P1-1
// observation-masking projection: only the newest 1-2 tool images stay as
// native image payloads, older screenshots fold to resolution/path/status text
// summaries. The source conversation is never mutated.
func (s *promptGuardState) projectToolImages(messages []synth.ChatMessage) []synth.ChatMessage {
	if s == nil {
		return config.ProjectToolImageWindow(messages)
	}
	return config.ProjectToolImageWindow(messages)
}
