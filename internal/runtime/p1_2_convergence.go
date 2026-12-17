package runtime

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const (
	editCheckpointTag            = "<edit-checkpoint>"
	verifyBeforeFinishTag        = "<verify-before-finish>"
	editCheckpointReadOnlyStreak = 6
)

// guardProgress summarizes the conversation history observed by the guard:
// completed tool rounds (for observation masking) and phase signals for the
// orient -> edit -> verify convergence guards.
type guardProgress struct {
	totalToolRounds    int
	toolMsgRounds      []int
	toolNameByCallID   map[string]string
	hasAnyToolCall     bool
	hasMutatingCall    bool
	readOnlyStreak     int
	editsCount         int
	hasVerifyAfterEdit bool
	modifiedFiles      map[string]int
}

type guardCallClass struct {
	mutating       bool
	verify         bool
	editsWorkspace bool
	modifiedPaths  []string
}

var guardFileEditTools = map[string]bool{
	"write_file":      true,
	"edit_file":       true,
	"apply_patch":     true,
	"create_file":     true,
	"delete_file":     true,
	"move_file":       true,
	"patch_file":      true,
	"replace_in_file": true,
}

var guardShellTools = map[string]bool{
	"bash":          true,
	"shell":         true,
	"run_command":   true,
	"exec":          true,
	"terminal":      true,
	"shell_persist": true,
}

var guardReadOnlyTools = map[string]bool{
	"read_file":           true,
	"read_tool_output":    true,
	"list_dir":            true,
	"grep":                true,
	"glob":                true,
	"repo_map":            true,
	"diagnostics":         true,
	"task_output":         true,
	"task_list":           true,
	"tool_search":         true,
	"web_search":          true,
	"web_fetch":           true,
	"ask_user":            true,
	"goal":                true,
	"memory_read":         true,
	"memory_search":       true,
	"browser_screenshot":  true,
	"browser_observe":     true,
	"browser_extract":     true,
	"browser_open":        true,
	"computer_screenshot": true,
	"computer_windows":    true,
	"computer_displays":   true,
	"cron_list":           true,
	"analyze_image":       true,
	"images_understand":   true,
	"audios_understand":   true,
	"videos_understand":   true,
	"transcribe_audio":    true,
	"team_board":          true,
}

var guardComputerWriteTools = map[string]bool{
	"computer_click":  true,
	"computer_type":   true,
	"computer_key":    true,
	"computer_drag":   true,
	"computer_scroll": true,
	"computer_focus":  true,
	"computer_move":   true,
}

var guardBrowserWriteTools = map[string]bool{
	"browser_click":   true,
	"browser_type":    true,
	"browser_program": true,
}

var guardVerifyCommandPrefixes = []string{
	"go test", "go build", "go vet",
	"pytest", "python -m pytest", "python3 -m pytest",
	"npm test", "npm run test", "npm run build", "npm run lint",
	"yarn test", "yarn build", "yarn lint", "pnpm test", "pnpm build",
	"cargo test", "cargo build", "cargo check",
	"ctest", "make", "mvn test", "mvn package", "mvn verify",
	"gradle test", "./gradlew test", "gradle build", "./gradlew build",
	"dotnet test", "dotnet build", "tsc", "npx tsc", "eslint", "golangci-lint",
	"ruff", "mypy", "jest", "vitest", "rspec", "tox",
	"test", "verify", "lint", "build", "check", "compile",
}

func scanGuardProgress(messages []synth.ChatMessage, cwd string) guardProgress {
	p := guardProgress{
		toolMsgRounds:    make([]int, len(messages)),
		toolNameByCallID: map[string]string{},
		modifiedFiles:    map[string]int{},
	}
	currentRound := 0
	callSeq := 0
	lastEditSeq := -1
	lastVerifySeq := -1
	for idx, m := range messages {
		switch strings.ToLower(strings.TrimSpace(m.Role)) {
		case "assistant":
			if len(m.ToolCalls) == 0 {
				p.readOnlyStreak = 0
				continue
			}
			currentRound++
			p.totalToolRounds++
			p.hasAnyToolCall = true
			roundMutating := false
			for _, tc := range m.ToolCalls {
				callSeq++
				name := strings.ToLower(strings.TrimSpace(tc.Name))
				if tc.ID != "" {
					p.toolNameByCallID[tc.ID] = name
				}
				args := parseGuardArgs(tc.Arguments)
				cls := classifyGuardCall(name, args, cwd)
				if cls.verify && lastEditSeq >= 0 {
					lastVerifySeq = callSeq
				}
				if cls.mutating {
					p.hasMutatingCall = true
					roundMutating = true
					if cls.editsWorkspace {
						p.editsCount++
						lastEditSeq = callSeq
						for _, path := range cls.modifiedPaths {
							if norm := normalizeGuardPath(path, cwd); norm != "" {
								p.modifiedFiles[norm] = currentRound
							}
						}
					}
				}
			}
			if roundMutating {
				p.readOnlyStreak = 0
			} else {
				p.readOnlyStreak++
			}
		case "tool":
			round := currentRound
			if round == 0 {
				round = 1
			}
			p.toolMsgRounds[idx] = round
		}
	}
	if lastEditSeq >= 0 {
		p.hasVerifyAfterEdit = lastVerifySeq > lastEditSeq
	}
	return p
}

func parseGuardArgs(raw string) map[string]any {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return nil
	}
	return parsed
}

func guardArgString(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func classifyGuardCall(name string, args map[string]any, cwd string) guardCallClass {
	if name == "" {
		return guardCallClass{}
	}
	if guardFileEditTools[name] {
		return guardCallClass{
			mutating:       true,
			editsWorkspace: true,
			modifiedPaths:  extractGuardModifiedPaths(name, args),
		}
	}
	if guardShellTools[name] {
		cmd := guardArgString(args, "command", "cmd", "script")
		if guardCommandIsVerify(cmd) {
			return guardCallClass{verify: true}
		}
		if cwd == "" {
			cwd = "."
		}
		if security.BashReadOnlyInCwd(cmd, cwd) {
			return guardCallClass{}
		}
		return guardCallClass{mutating: true, editsWorkspace: true}
	}
	if name == "run_code" || name == "global_mutator" {
		return guardCallClass{mutating: true, editsWorkspace: true}
	}
	if guardComputerWriteTools[name] || guardBrowserWriteTools[name] {
		return guardCallClass{mutating: true}
	}
	if name == "spawn_agent" {
		if v, ok := args["read_only"].(bool); ok && !v {
			return guardCallClass{mutating: true, editsWorkspace: true}
		}
		return guardCallClass{}
	}
	if strings.HasPrefix(name, "mcp__") {
		lower := strings.ToLower(name)
		for _, hint := range []string{"read", "get", "list", "search", "status", "describe", "show"} {
			if strings.Contains(lower, hint) {
				return guardCallClass{}
			}
		}
		return guardCallClass{mutating: true}
	}
	if guardReadOnlyTools[name] {
		return guardCallClass{}
	}
	if strings.HasPrefix(name, "lsp_") || strings.HasPrefix(name, "read_") ||
		strings.HasPrefix(name, "list_") || strings.HasPrefix(name, "git_") ||
		strings.HasPrefix(name, "memory_") || strings.HasPrefix(name, "skill_") ||
		strings.HasPrefix(name, "todo_") || strings.HasPrefix(name, "task_") ||
		strings.HasPrefix(name, "cron_") {
		return guardCallClass{}
	}
	// Verify-style tools named e.g. run_tests / verify_patch.
	lower := strings.ToLower(name)
	for _, hint := range []string{"verify", "test", "lint", "build", "check"} {
		if strings.Contains(lower, hint) {
			return guardCallClass{verify: true}
		}
	}
	// Mutating utility tools that do not edit workspace files.
	switch name {
	case "edit_image", "generate_image", "generate_music", "generate_video",
		"image_reverse_search", "text_to_speech", "memory_save",
		"cron_create", "cron_delete", "cron_update", "mcp_add_server", "todo_write":
		return guardCallClass{mutating: true}
	}
	return guardCallClass{}
}

func extractGuardModifiedPaths(name string, args map[string]any) []string {
	var paths []string
	if args == nil {
		return nil
	}
	for _, k := range []string{"path", "file_path", "filePath", "file", "target_file", "filename"} {
		if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
			paths = append(paths, strings.TrimSpace(v))
		}
	}
	if name == "apply_patch" {
		for _, k := range []string{"patch", "input", "diff", "content"} {
			if v, ok := args[k].(string); ok && strings.Contains(v, "File:") {
				paths = append(paths, parseGuardPatchPaths(v)...)
			}
		}
	}
	return paths
}

var (
	guardPatchHeaderRe = regexp.MustCompile(`(?m)^\*\*\*\s+(?:Add|Update|Delete|Move to)\s+File:\s*(.+?)\s*$`)
	guardPatchPlusRe   = regexp.MustCompile(`(?m)^\+\+\+\s+b/(.+?)\s*$`)
	guardPatchMinusRe  = regexp.MustCompile(`(?m)^---\s+a/(.+?)\s*$`)
)

func parseGuardPatchPaths(patch string) []string {
	var out []string
	for _, re := range []*regexp.Regexp{guardPatchHeaderRe, guardPatchPlusRe, guardPatchMinusRe} {
		for _, m := range re.FindAllStringSubmatch(patch, -1) {
			if len(m) == 2 && strings.TrimSpace(m[1]) != "" {
				out = append(out, strings.TrimSpace(m[1]))
			}
		}
	}
	return out
}

func normalizeGuardPath(p, cwd string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = filepath.ToSlash(filepath.Clean(p))
	if cwd != "" && filepath.IsAbs(filepath.FromSlash(p)) {
		if rel, err := filepath.Rel(cwd, filepath.FromSlash(p)); err == nil && !strings.HasPrefix(rel, "..") {
			p = filepath.ToSlash(rel)
		}
	}
	return strings.TrimPrefix(p, "./")
}

func guardCommandIsVerify(cmd string) bool {
	c := strings.ToLower(strings.TrimSpace(cmd))
	if c == "" {
		return false
	}
	for _, seg := range splitGuardCommandSegments(c) {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		seg = stripGuardEnvAssignments(seg)
		for _, prefix := range guardVerifyCommandPrefixes {
			if seg == prefix || strings.HasPrefix(seg, prefix+" ") || strings.HasPrefix(seg, prefix+"\t") {
				return true
			}
		}
	}
	return false
}

func splitGuardCommandSegments(cmd string) []string {
	repl := strings.NewReplacer("&&", "\n", "||", "\n", ";", "\n", "|", "\n", "&", "\n")
	return strings.Split(repl.Replace(cmd), "\n")
}

func stripGuardEnvAssignments(seg string) string {
	fields := strings.Fields(seg)
	for len(fields) > 0 && strings.Contains(fields[0], "=") && !strings.HasPrefix(fields[0], "=") && !strings.Contains(fields[0], "/") {
		fields = fields[1:]
	}
	return strings.Join(fields, " ")
}
