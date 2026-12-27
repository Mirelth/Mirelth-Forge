package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/ternui"
)

// runModels implements `forge models [关键词]`.
func runModels(ctx context.Context, ov config.Overrides, args []string, limit int, allowSurface bool) int {
	// `forge models list` is accepted as the explicit list form.
	if len(args) > 0 && args[0] == "list" {
		args = args[1:]
	}
	query := strings.Join(args, " ")
	if allowSurface {
		if st, err := os.Stdout.Stat(); err == nil && (st.Mode()&os.ModeCharDevice) != 0 {
			if ran, code := ternui.RunModels(ctx, query, ov.Provider, limit, version); ran {
				return code
			}
		}
	}
	fmt.Println(config.FormatCatalog(query, ov.Provider, limit))
	return 0
}
