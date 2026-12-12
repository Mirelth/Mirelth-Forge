package main

import (
	"context"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
)

// runServe dispatches the headless serve modes. ok reports that one was
// selected, in which case code is the process exit code.
func runServe(ctx context.Context, cfg config.Config, opts cliOptions) (code int, ok bool) {
	switch {
	case opts.rpcMode:
		return runtime.ServeRPCWithAskUser(ctx, cfg), true
	case opts.acpMode:
		return runtime.ServeACP(ctx, cfg), true
	case opts.serveAGUI != "":
		return runtime.ServeAGUI(ctx, cfg, opts.serveAGUI, opts.aguiToken), true
	}
	return 0, false
}
