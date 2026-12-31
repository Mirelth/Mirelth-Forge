package config

import (
	"strings"
	"testing"
)

func TestAnthropicCachePrefixIncludesUserInstructions(t *testing.T) {
	sys := "base prompt\n\n<user-instructions>\nRULE_MARKER_1\n</user-instructions>\n\n<environment>\nDate: today\n</environment>"
	blocks := buildAnthropicSystemBlocks(sys)
	if len(blocks) != 2 {
		t.Fatalf("system blocks = %d, want 2", len(blocks))
	}
	staticText, _ := blocks[0]["text"].(string)
	dynamicText, _ := blocks[1]["text"].(string)
	if blocks[0]["cache_control"] == nil {
		t.Fatal("static prefix must carry cache_control")
	}
	if !strings.Contains(staticText, "RULE_MARKER_1") {
		t.Fatalf("user instructions not in cached prefix: %q", staticText)
	}
	if strings.Contains(dynamicText, "RULE_MARKER_1") {
		t.Fatalf("user instructions leaked into uncached tail: %q", dynamicText)
	}
	if blocks[1]["cache_control"] != nil {
		t.Fatal("dynamic tail must stay uncached")
	}
}
