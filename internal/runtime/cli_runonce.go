package runtime

import (
	"context"
	"fmt"
	"os"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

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
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] %v\n", err)
		return 1
	}
	return 0
}
