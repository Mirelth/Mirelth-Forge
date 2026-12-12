package main

import (
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

// runModels implements `forge models [关键词]`.
func runModels(ov config.Overrides, args []string, limit int) int {
	// `forge models list` is accepted as the explicit list form.
	if len(args) > 0 && args[0] == "list" {
		args = args[1:]
	}
	query := strings.Join(args, " ")
	fmt.Println(config.FormatCatalog(query, ov.Provider, limit))
	return 0
}
