package main

import (
	"context"
	"fmt"
	"os"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
)

// runMCP implements `forge mcp serve` and `forge mcp auth`.
func runMCP(ctx context.Context, cfg config.Config, positional []string, yes bool) int {
	if len(positional) < 2 {
		fmt.Fprintln(os.Stderr, "用法：forge mcp serve | forge mcp auth <服务器名称>")
		return 1
	}
	switch positional[1] {
	case "auth":
		if len(positional) < 3 {
			fmt.Fprintln(os.Stderr, "用法：forge mcp auth <服务器名称>（在 mcp.json 中配置 url 与 oauth）")
			return 1
		}
		if err := mcpext.RunOAuthFlow(ctx, cfg, positional[2], os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "OAuth 授权失败：%v\n", err)
			return 1
		}
		return 0
	case "serve":
		return runtime.ServeMCP(ctx, cfg, yes)
	default:
		fmt.Fprintln(os.Stderr, "用法：forge mcp serve | forge mcp auth <服务器名称>")
		return 1
	}
}
