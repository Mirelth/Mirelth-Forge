package runtime

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

// FormatDoctorReport inspects Forge's local environment (provider/key,
// sandbox/container, git workspace, MCP servers, LSP binaries, pending trust
// notices, and Morning Digest queue) and returns a human-readable diagnostic
// report shared by `forge doctor` and `/doctor`.
func FormatDoctorReport(ctx context.Context, cfg config.Config, eng *Engine) string {
	var b strings.Builder
	b.WriteString(i18n.T("Forge 环境体检报告 (doctor)\n"))
	b.WriteString(strings.Repeat("─", 40) + "\n")

	// 1. Provider & API key
	if w := config.Warning(cfg); w != "" {
		b.WriteString(fmt.Sprintf("  [!] Provider: %s / %s — %s\n", cfg.Provider, cfg.Model, w))
	} else {
		b.WriteString(fmt.Sprintf("  [✓] Provider: %s / %s (ctx=%s)\n", cfg.Provider, cfg.Model, config.FormatContextLength(cfg.ContextLength)))
	}

	// 2. Sandbox & container
	cinfo := security.DetectContainer()
	sbStatus := "on"
	if !cfg.Sandbox {
		sbStatus = "off"
	}
	if cinfo.InContainer {
		b.WriteString(fmt.Sprintf("  [!] Sandbox: %s (container detected: %s)\n", sbStatus, cinfo.Evidence))
	} else {
		b.WriteString(fmt.Sprintf("  [✓] Sandbox: %s\n", sbStatus))
	}

	// 3. Git workspace
	if team.IsGitRepo(cfg.Cwd) {
		b.WriteString(fmt.Sprintf("  [✓] Workspace: %s (git repo)\n", cfg.Cwd))
	} else {
		b.WriteString(fmt.Sprintf("  [!] Workspace: %s (non-git; worktree/undo snapshots limited)\n", cfg.Cwd))
	}

	// 4. Pending project trust notices
	if n := mcpext.PendingProjectNotice(cfg); n != "" {
		b.WriteString(fmt.Sprintf("  [!] MCP trust: %s (/mcp-trust)\n", n))
	}
	if wn := security.PendingWASMNotice(cfg.DataDir, filepath.Join(cfg.Cwd, ".forge", "wasm")); wn != "" {
		b.WriteString(fmt.Sprintf("  [!] WASM trust: %s (/wasm-trust)\n", wn))
	}

	// 5. MCP live status
	if eng != nil && eng.MCP != nil {
		if len(eng.MCP.Status) == 0 {
			b.WriteString("  [-] MCP: no servers configured\n")
		} else {
			for _, st := range eng.MCP.Status {
				icon := "✓"
				if strings.Contains(strings.ToLower(st), "fail") || strings.Contains(st, "失败") || strings.Contains(strings.ToLower(st), "error") {
					icon = "✗"
				}
				b.WriteString(fmt.Sprintf("  [%s] MCP %s\n", icon, st))
			}
		}
	}

	// 6. Common LSP binaries
	lspBins := []struct {
		lang string
		bin  string
		hint string
	}{
		{"Go", "gopls", "go install golang.org/x/tools/gopls@latest"},
		{"TS/JS", "typescript-language-server", "npm i -g typescript-language-server typescript"},
		{"Python", "pyright-langserver", "npm i -g pyright"},
		{"Rust", "rust-analyzer", "rustup component add rust-analyzer"},
		{"C/C++", "clangd", "apt/brew install clangd"},
	}
	var foundLSP, missingLSP []string
	for _, item := range lspBins {
		if _, err := exec.LookPath(item.bin); err == nil {
			foundLSP = append(foundLSP, item.lang+"("+item.bin+")")
		} else {
			missingLSP = append(missingLSP, item.lang+": "+item.hint)
		}
	}
	if len(foundLSP) > 0 {
		b.WriteString("  [✓] LSP installed: " + strings.Join(foundLSP, ", ") + "\n")
	} else {
		b.WriteString("  [-] LSP installed: none\n")
	}
	if len(missingLSP) > 0 {
		b.WriteString("  [-] LSP optional missing:\n")
		for _, m := range missingLSP {
			b.WriteString("      - " + m + "\n")
		}
	}

	// 7. Pending Morning Digest entries
	if entries, err := team.NewDigestStore(cfg.DataDir).List(); err == nil {
		pending := 0
		for _, e := range entries {
			if strings.EqualFold(e.Status, "pending") {
				pending++
			}
		}
		if pending > 0 {
			b.WriteString(fmt.Sprintf("  [!] Morning Digest: %d pending (run `forge digest list` or `/digest`)\n", pending))
		} else {
			b.WriteString("  [✓] Morning Digest: 0 pending\n")
		}
	}

	return strings.TrimRight(b.String(), "\n")
}
