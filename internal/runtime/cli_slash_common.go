package runtime

import (
	"context"
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

// slashContext carries the parsed slash command and the shared output buffer
// into the per-family handlers.
type slashContext struct {
	ctx           context.Context
	eng           *Engine
	cmd           string
	args          []string
	argStr        string
	pendingImages *[]string
	out           strings.Builder
}

// slashHandler runs one command family. handled reports whether cmd belongs
// to the family; quit reports that the caller should exit the session.
type slashHandler func(sc *slashContext) (handled, quit bool)

func slashUnknown(sc *slashContext) (string, bool) {
	fmt.Fprintf(&sc.out, i18n.T("未知命令 /%s，输入 /help 查看帮助。"), sc.cmd)
	return sc.out.String(), false
}
