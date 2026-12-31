package main

import (
	"context"
	"fmt"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
)

// runDoctor implements `forge doctor`, inspecting local provider configuration,
// sandbox status, git repo, MCP/LSP availability, trust notices, and pending
// Morning Digest items without sending any LLM request.
func runDoctor(ctx context.Context, cfg config.Config) int {
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err == nil && eng != nil {
		defer eng.Close()
	}
	fmt.Println(runtime.FormatDoctorReport(ctx, cfg, eng))
	return 0
}
