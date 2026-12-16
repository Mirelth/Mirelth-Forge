package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

type runOnceUsage struct {
	InputTokens         int     `json:"input_tokens"`
	OutputTokens        int     `json:"output_tokens"`
	CacheReadTokens     int     `json:"cache_read_tokens"`
	CacheCreationTokens int     `json:"cache_creation_tokens"`
	CostUSD             float64 `json:"cost_usd"`
	Error               string  `json:"error,omitempty"`
}

func writeRunOnceUsage(path string, eng *Engine, runErr error) {
	u := eng.UsageSnapshot()
	payload := runOnceUsage{
		InputTokens:         u.InputTokens,
		OutputTokens:        u.OutputTokens,
		CacheReadTokens:     u.CacheReadTokens,
		CacheCreationTokens: u.CacheCreationTokens,
		CostUSD:             u.CostUSD,
	}
	if runErr != nil {
		payload.Error = runErr.Error()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "[warn] failed to create usage dir: %v\n", err)
		return
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "[warn] failed to marshal usage: %v\n", err)
		return
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "[warn] failed to write usage file: %v\n", err)
	}
}

func RunOnce(ctx context.Context, cfg config.Config, prompt string, images []string) int {
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			fmt.Fprintf(os.Stderr, i18n.T("[denied] 非交互模式拒绝 %s %s（自动授权请加 --yes）\n"), req.ToolName, req.Detail)
			return tools.ChoiceNo
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] %v\n", err)
		return 1
	}
	defer eng.Close()

	out, err := eng.RunTurn(ctx, prompt, images,
		func(tok string) { fmt.Print(tok) },
		nil,
		func(kind, info string) {
			if kind == "call" {
				fmt.Fprintf(os.Stderr, "[tool] %s\n", info)
			}
		},
	)
	fmt.Println()
	if out != nil {
		for _, w := range out.Warnings {
			fmt.Fprintf(os.Stderr, "[warn] %s\n", w)
		}
	}
	if usagePath := strings.TrimSpace(os.Getenv("FORGE_USAGE_JSON")); usagePath != "" {
		writeRunOnceUsage(usagePath, eng, err)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] %v\n", err)
		return 1
	}
	return 0
}
