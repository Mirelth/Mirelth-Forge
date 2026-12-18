package runtime

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"runtime"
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
	mutating        bool
	verify          bool
	editsWorkspace  bool
	verifyAfterEdit bool
	modifiedPaths   []string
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
	"batch_read":          true,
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
	"verify", "lint", "build", "check", "compile",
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
				if cls.verify && (cls.verifyAfterEdit || !cls.editsWorkspace) {
					lastVerifySeq = callSeq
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
		p.hasVerifyAfterEdit = lastVerifySeq >= lastEditSeq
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
		return classifyGuardShellCommand(cmd, cwd)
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
			return guardCallClass{verify: true, verifyAfterEdit: true}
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

// shellSegment is one simple command extracted from a shell string with
// redirections and heredoc bodies removed.
type shellSegment struct {
	text         string
	writeTargets []string
}

type shellHeredoc struct {
	delim     string
	stripTabs bool
}

type guardShellEvent struct {
	edit   bool
	verify bool
	paths  []string
}

func classifyGuardShellCommand(cmd, cwd string) guardCallClass {
	events := collectGuardShellEvents(cmd, cwd, 0)
	var cls guardCallClass
	lastEdit := -1
	lastVerify := -1
	for i, ev := range events {
		if ev.edit {
			cls.mutating = true
			cls.editsWorkspace = true
			lastEdit = i
			cls.modifiedPaths = append(cls.modifiedPaths, ev.paths...)
		}
		if ev.verify {
			cls.verify = true
			lastVerify = i
		}
	}
	if cls.verify && (lastEdit < 0 || lastVerify > lastEdit) {
		cls.verifyAfterEdit = true
	}
	return cls
}

func collectGuardShellEvents(cmd, cwd string, depth int) []guardShellEvent {
	if depth > 4 {
		return nil
	}
	if cwd == "" {
		cwd = "."
	}
	var events []guardShellEvent
	for _, seg := range splitShellSegments(cmd) {
		// Command substitutions nested in this segment are analysed
		// recursively and execute before the outer command.
		for _, sub := range extractShellSubstitutions(seg.text) {
			events = append(events, collectGuardShellEvents(sub, cwd, depth+1)...)
		}
		tokens := guardSegmentTokens(seg.text)
		if len(tokens) == 0 {
			if len(seg.writeTargets) > 0 {
				events = append(events, guardShellEvent{edit: true, paths: append([]string(nil), seg.writeTargets...)})
			}
			continue
		}
		if strings.HasPrefix(cleanShellWord(tokens[0]), "#") {
			continue
		}
		tokens, syntaxOnly := normalizeGuardShellTokens(tokens)
		if len(tokens) == 0 || syntaxOnly {
			if len(seg.writeTargets) > 0 {
				events = append(events, guardShellEvent{edit: true, paths: append([]string(nil), seg.writeTargets...)})
			}
			continue
		}
		if guardTokensAreVerify(tokens) {
			events = append(events, guardShellEvent{verify: true})
			continue
		}
		readOnly := guardSegmentIsReadOnly(tokens, cwd)
		if readOnly && len(seg.writeTargets) == 0 {
			continue
		}
		paths := append([]string(nil), seg.writeTargets...)
		paths = append(paths, inferGuardSegmentEditPaths(tokens)...)
		events = append(events, guardShellEvent{edit: true, paths: paths})
	}
	return events
}

func isGuardGroupingToken(t string) bool {
	switch t {
	case "(", ")", "()", "{", "}", "((", "))", "[[", "]]", ";;", ";":
		return true
	}
	return false
}

// isGuardFunctionName reports whether name is a valid shell function identifier.
func isGuardFunctionName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}

// isGuardFunctionDefToken recognizes a POSIX function definition head such as
// "f()" or "f(){" that appears embedded in a one-line function segment.
func isGuardFunctionDefToken(tok string) bool {
	t := strings.TrimRight(strings.TrimSpace(tok), "{")
	t = strings.TrimSpace(t)
	if !strings.HasSuffix(t, "()") {
		return false
	}
	return isGuardFunctionName(strings.TrimSuffix(t, "()"))
}

// normalizeGuardShellTokens strips shell syntax that is not a command:
// control keywords/grouping tokens, arithmetic/condition constructs and
// wrapper prefixes (time/env/command). It returns syntaxOnly=true for
// segments that only contain shell syntax (e.g. "for x in *", "done", "[[ -f x ]]").
func normalizeGuardShellTokens(tokens []string) ([]string, bool) {
	cleaned := make([]string, 0, len(tokens))
	for _, t := range tokens {
		cleaned = append(cleaned, cleanShellWord(t))
	}
	if len(cleaned) > 0 {
		last := cleaned[len(cleaned)-1]
		if !strings.Contains(last, "$((") {
			trimmed := strings.TrimRight(last, ")}")
			if trimmed != last {
				if trimmed == "" {
					cleaned = cleaned[:len(cleaned)-1]
				} else {
					cleaned[len(cleaned)-1] = trimmed
				}
			}
		}
	}
	for len(cleaned) > 0 {
		first := cleaned[0]
		if strings.TrimSpace(first) == "" || isGuardGroupingToken(first) {
			cleaned = cleaned[1:]
			continue
		}
		if strings.HasPrefix(first, "((") || strings.HasPrefix(first, "$((") || strings.HasPrefix(first, "[[") {
			return nil, true
		}
		trimmedLeft := strings.TrimLeft(first, "({")
		if trimmedLeft == "" {
			cleaned = cleaned[1:]
			continue
		}
		if trimmedLeft != first {
			cleaned[0] = trimmedLeft
			first = trimmedLeft
		}
		if isGuardFunctionDefToken(first) {
			cleaned = cleaned[1:]
			continue
		}
		if len(cleaned) > 1 && cleaned[1] == "()" && isGuardFunctionName(first) {
			// `f () { cmd; }` keeps the empty parens as a separate token.
			cleaned = cleaned[2:]
			continue
		}
		if strings.HasSuffix(first, ")") && !strings.HasPrefix(first, "(") && len(first) > 1 {
			// case-pattern label such as "*.go)" introduces the following command.
			cleaned = cleaned[1:]
			continue
		}
		lower := strings.ToLower(first)
		if lower == "[" || lower == "test" {
			return nil, true
		}
		switch lower {
		case "for", "select":
			return nil, true
		case "case":
			// `case WORD in` introduces pattern labels on the same or following
			// segments; strip the header so an embedded one-line command is
			// still classified instead of discarding the whole segment.
			cleaned = cleaned[1:]
			foundIn := false
			for i, t := range cleaned {
				if strings.EqualFold(t, "in") {
					cleaned = cleaned[i+1:]
					foundIn = true
					break
				}
			}
			if !foundIn || len(cleaned) == 0 {
				return nil, true
			}
			continue
		case "function":
			// Strip `function` and an optional bare function name so a one-line
			// `function f { cmd; }` segment still classifies cmd.
			cleaned = cleaned[1:]
			if len(cleaned) > 0 && !isGuardGroupingToken(cleaned[0]) &&
				!strings.HasPrefix(cleaned[0], "{") && !isGuardFunctionDefToken(cleaned[0]) {
				cleaned = cleaned[1:]
			}
			if len(cleaned) == 0 {
				return nil, true
			}
			continue
		case "do", "then", "else", "elif", "if", "while", "until", "!", "builtin", "nohup":
			cleaned = cleaned[1:]
			continue
		case "done", "fi", "esac", "}":
			cleaned = cleaned[1:]
			continue
		case "time":
			cleaned = cleaned[1:]
			for len(cleaned) > 0 && strings.HasPrefix(cleaned[0], "-") {
				cleaned = cleaned[1:]
			}
			continue
		case "command":
			cleaned = cleaned[1:]
			for len(cleaned) > 0 && strings.HasPrefix(cleaned[0], "-") {
				cleaned = cleaned[1:]
			}
			continue
		case "env":
			cleaned = cleaned[1:]
			for len(cleaned) > 0 {
				t := cleaned[0]
				if t == "-u" && len(cleaned) > 1 {
					cleaned = cleaned[2:]
					continue
				}
				if strings.HasPrefix(t, "-") || looksLikeGuardEnvAssignment(t) {
					cleaned = cleaned[1:]
					continue
				}
				break
			}
			continue
		}
		break
	}
	if len(cleaned) > 0 {
		if t := strings.TrimLeft(cleaned[0], "({"); t != cleaned[0] {
			if t == "" {
				cleaned = cleaned[1:]
			} else {
				cleaned[0] = t
			}
		}
	}
	return cleaned, false
}

// splitShellSegments tokenizes a shell command into simple command segments,
// honoring single/double quotes, backslash escapes, backticks, $(...) command
// substitutions and heredoc bodies. Redirection targets that write files are
// recorded on the segment; fd duplications (2>&1) and null-device redirects
// are ignored.
func splitShellSegments(cmd string) []shellSegment {
	var segs []shellSegment
	var cur []byte
	var writes []string
	var pending []shellHeredoc
	flush := func() {
		text := strings.TrimSpace(string(cur))
		cur = cur[:0]
		if text != "" || len(writes) > 0 {
			segs = append(segs, shellSegment{
				text:         text,
				writeTargets: append([]string(nil), writes...),
			})
		}
		writes = nil
	}
	stripTrailingFD := func() {
		j := len(cur)
		for j > 0 && cur[j-1] >= '0' && cur[j-1] <= '9' {
			j--
		}
		if j == len(cur) {
			return
		}
		if j == 0 || cur[j-1] == ' ' || cur[j-1] == '\t' {
			cur = cur[:j]
		}
	}
	addWriteTarget := func(target string) {
		if isNullShellDevice(target) {
			return
		}
		if target = strings.TrimSpace(target); target != "" {
			writes = append(writes, target)
		}
	}
	i := 0
	n := len(cmd)
	for i < n {
		c := cmd[i]
		if c == '\'' {
			cur = append(cur, c)
			i++
			for i < n {
				cur = append(cur, cmd[i])
				if cmd[i] == '\'' {
					i++
					break
				}
				i++
			}
			continue
		}
		if c == '"' {
			cur = append(cur, c)
			i++
			for i < n {
				ch := cmd[i]
				if ch == '\\' && i+1 < n {
					cur = append(cur, ch, cmd[i+1])
					i += 2
					continue
				}
				cur = append(cur, ch)
				i++
				if ch == '"' {
					break
				}
			}
			continue
		}
		if c == '\\' && i+1 < n {
			if cmd[i+1] == '\n' || cmd[i+1] == '\r' {
				i += 2
				if cmd[i-1] == '\r' && i < n && cmd[i] == '\n' {
					i++
				}
				continue
			}
			cur = append(cur, c, cmd[i+1])
			i += 2
			continue
		}
		if c == '`' {
			cur = append(cur, c)
			i++
			for i < n {
				cur = append(cur, cmd[i])
				if cmd[i] == '\\' && i+1 < n {
					cur = append(cur, cmd[i+1])
					i += 2
					continue
				}
				if cmd[i] == '`' {
					i++
					break
				}
				i++
			}
			continue
		}
		if c == '$' && i+1 < n && cmd[i+1] == '(' {
			start := i
			i += 2
			depth := 1
			for i < n && depth > 0 {
				ch := cmd[i]
				switch ch {
				case '\'':
					i++
					for i < n && cmd[i] != '\'' {
						i++
					}
					if i < n {
						i++
					}
				case '"':
					i++
					for i < n {
						if cmd[i] == '\\' && i+1 < n {
							i += 2
							continue
						}
						if cmd[i] == '"' {
							i++
							break
						}
						i++
					}
				case '(':
					depth++
					i++
				case ')':
					depth--
					i++
				default:
					i++
				}
			}
			cur = append(cur, cmd[start:i]...)
			continue
		}
		if c == '\n' || c == '\r' {
			flush()
			if c == '\r' && i+1 < n && cmd[i+1] == '\n' {
				i++
			}
			i++
			for _, hd := range pending {
				for i < n {
					lineStart := i
					for i < n && cmd[i] != '\n' {
						i++
					}
					line := strings.TrimSuffix(cmd[lineStart:i], "\r")
					if i < n {
						i++
					}
					if hd.stripTabs {
						line = strings.TrimLeft(line, "\t")
					}
					if line == hd.delim {
						break
					}
				}
			}
			pending = nil
			continue
		}
		if c == '#' && shellCommentStart(cur) {
			for i < n && cmd[i] != '\n' && cmd[i] != '\r' {
				i++
			}
			continue
		}
		if c == '<' {
			if strings.HasPrefix(cmd[i:], "<<<") {
				i += 3
				_, next := readShellWord(cmd, i)
				i = next
				continue
			}
			if strings.HasPrefix(cmd[i:], "<<") {
				i += 2
				stripTabs := false
				if i < n && cmd[i] == '-' {
					stripTabs = true
					i++
				}
				delim, next := readShellWord(cmd, i)
				i = next
				if delim != "" {
					pending = append(pending, shellHeredoc{delim: delim, stripTabs: stripTabs})
				}
				continue
			}
			stripTrailingFD()
			i++
			_, next := readShellWord(cmd, i)
			i = next
			continue
		}
		if c == '>' {
			stripTrailingFD()
			if strings.HasPrefix(cmd[i:], ">&") {
				i += 2
				if i < n && (cmd[i] == '-' || (cmd[i] >= '0' && cmd[i] <= '9')) {
					i++
					continue
				}
				target, next := readShellWord(cmd, i)
				addWriteTarget(target)
				i = next
				continue
			}
			if strings.HasPrefix(cmd[i:], ">>") {
				i += 2
			} else {
				i++
			}
			if i < n && cmd[i] == '|' {
				i++
			}
			target, next := readShellWord(cmd, i)
			addWriteTarget(target)
			i = next
			continue
		}
		if c == '&' {
			if i+1 < n && cmd[i+1] == '>' {
				i += 2
				if i < n && cmd[i] == '>' {
					i++
				}
				target, next := readShellWord(cmd, i)
				addWriteTarget(target)
				i = next
				continue
			}
			flush()
			if i+1 < n && cmd[i+1] == '&' {
				i += 2
			} else {
				i++
			}
			continue
		}
		if c == '|' || c == ';' {
			flush()
			if c == '|' && i+1 < n && (cmd[i+1] == '|' || cmd[i+1] == '&') {
				i += 2
			} else {
				i++
			}
			continue
		}
		cur = append(cur, c)
		i++
	}
	flush()
	return segs
}

func shellCommentStart(cur []byte) bool {
	if len(cur) == 0 {
		return true
	}
	last := cur[len(cur)-1]
	return last == ' ' || last == '\t'
}

func extractShellSubstitutions(text string) []string {
	var out []string
	i, n := 0, len(text)
	for i < n {
		c := text[i]
		switch c {
		case '\'':
			i++
			for i < n && text[i] != '\'' {
				i++
			}
			if i < n {
				i++
			}
		case '"':
			i++
			for i < n {
				ch := text[i]
				if ch == '\\' && i+1 < n {
					i += 2
					continue
				}
				if ch == '$' && i+1 < n && text[i+1] == '(' {
					sub, next := readShellSubstitution(text, i)
					if strings.TrimSpace(sub) != "" {
						out = append(out, sub)
					}
					i = next
					continue
				}
				if ch == '`' {
					end := strings.IndexByte(text[i+1:], '`')
					if end >= 0 {
						if sub := text[i+1 : i+1+end]; strings.TrimSpace(sub) != "" {
							out = append(out, sub)
						}
						i = i + 1 + end + 1
						continue
					}
				}
				if ch == '"' {
					i++
					break
				}
				i++
			}
		case '$':
			if i+1 < n && text[i+1] == '(' {
				sub, next := readShellSubstitution(text, i)
				if strings.TrimSpace(sub) != "" {
					out = append(out, sub)
				}
				i = next
				continue
			}
			i++
		case '`':
			end := strings.IndexByte(text[i+1:], '`')
			if end >= 0 {
				if sub := text[i+1 : i+1+end]; strings.TrimSpace(sub) != "" {
					out = append(out, sub)
				}
				i = i + 1 + end + 1
				continue
			}
			i++
		default:
			i++
		}
	}
	return out
}

func readShellSubstitution(text string, i int) (string, int) {
	// text[i] == '$', text[i+1] == '('
	start := i + 2
	i = start
	depth := 1
	n := len(text)
	for i < n && depth > 0 {
		switch text[i] {
		case '\'':
			i++
			for i < n && text[i] != '\'' {
				i++
			}
			if i < n {
				i++
			}
		case '"':
			i++
			for i < n {
				if text[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if text[i] == '$' && i+1 < n && text[i+1] == '(' {
					_, next := readShellSubstitution(text, i)
					i = next
					continue
				}
				if text[i] == '"' {
					i++
					break
				}
				i++
			}
		case '(':
			depth++
			i++
		case ')':
			depth--
			i++
		default:
			i++
		}
	}
	if depth != 0 {
		return "", i
	}
	if start < n && text[start] == '(' {
		// $((...)) is arithmetic expansion, not a command substitution.
		return "", i
	}
	return text[start : i-1], i
}

// readShellWord consumes one shell word starting at i (skipping leading
// horizontal whitespace) and returns it unquoted/unescaped plus the next index.
func readShellWord(cmd string, i int) (string, int) {
	n := len(cmd)
	for i < n && (cmd[i] == ' ' || cmd[i] == '\t') {
		i++
	}
	var b strings.Builder
	var quote byte
	for i < n {
		c := cmd[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				i++
				continue
			}
			if c == '\\' && quote == '"' && i+1 < n {
				b.WriteByte(cmd[i+1])
				i += 2
				continue
			}
			b.WriteByte(c)
			i++
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			i++
			continue
		}
		if c == '\\' && i+1 < n {
			b.WriteByte(cmd[i+1])
			i += 2
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ';' || c == '&' || c == '|' || c == '<' || c == '>' {
			break
		}
		b.WriteByte(c)
		i++
	}
	return b.String(), i
}

func isNullShellDevice(target string) bool {
	switch strings.ToLower(strings.TrimSpace(target)) {
	case "/dev/null", "/dev/stdin", "/dev/stdout", "/dev/stderr", "nul", "$null":
		return true
	}
	return false
}

func guardSegmentTokens(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	tokens := security.AnalyzeCommand(text, runtime.GOOS).Tokens
	for len(tokens) > 0 && looksLikeGuardEnvAssignment(tokens[0]) {
		tokens = tokens[1:]
	}
	return tokens
}

func looksLikeGuardEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		if c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

func guardTokensAreVerify(tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	joined := strings.ToLower(strings.Join(tokens, " "))
	joined = strings.TrimSpace(joined)
	for _, prefix := range guardVerifyCommandPrefixes {
		if joined == prefix || strings.HasPrefix(joined, prefix+" ") || strings.HasPrefix(joined, prefix+"\t") {
			return true
		}
	}
	return false
}

// guardCommandIsVerify reports whether any segment of a shell command runs a
// test/build/lint verification command.
func guardCommandIsVerify(cmd string) bool {
	for _, seg := range splitShellSegments(cmd) {
		tokens := guardSegmentTokens(seg.text)
		if len(tokens) == 0 || strings.HasPrefix(cleanShellWord(tokens[0]), "#") {
			continue
		}
		tokens, syntaxOnly := normalizeGuardShellTokens(tokens)
		if syntaxOnly || len(tokens) == 0 {
			continue
		}
		if guardTokensAreVerify(tokens) {
			return true
		}
	}
	return false
}

func guardSegmentIsReadOnly(tokens []string, cwd string) bool {
	if len(tokens) == 0 {
		return true
	}
	first := strings.ToLower(cleanShellWord(tokens[0]))
	switch first {
	case "cd", "pushd", "popd", "export", "set", "unset", "true", "false", ":", "alias", "shopt",
		"read", "shift", "printf", "type", "exit", "return", "break", "continue", "wait":
		return true
	}
	if guardPhaseLocalReadOnly(tokens) {
		return true
	}
	if cwd == "" {
		cwd = "."
	}
	return security.ReadOnlyCommandInCwd(tokens, cwd)
}

// guardPhaseLocalReadOnly extends the phase classifier's read-only set for
// common inspection commands that security.ReadOnlyCommandInCwd does not
// cover. It intentionally lives in the runtime phase heuristic so security
// policy behavior stays unchanged.
func guardPhaseLocalReadOnly(tokens []string) bool {
	if len(tokens) == 0 {
		return true
	}
	first := strings.ToLower(cleanShellWord(tokens[0]))
	switch first {
	case "grep", "egrep", "fgrep", "cut", "tr", "nl", "jq",
		"basename", "dirname", "realpath", "readlink", "md5sum", "sha256sum",
		"od", "strings", "printenv", "id", "hostname", "ps",
		"test", "[", "[[":
		return true
	case "sed":
		return !guardSedInPlace(tokens)
	case "uniq":
		return guardPositionalOutputPath(tokens, guardUniqValueFlags) == ""
	case "xxd":
		return guardPositionalOutputPath(tokens, guardXxdValueFlags) == ""
	case "diff", "tree", "sort":
		return !guardCommandWritesOutputFile(tokens)
	case "go":
		if len(tokens) < 2 {
			return true
		}
		switch strings.ToLower(cleanShellWord(tokens[1])) {
		case "list", "env", "doc", "version", "help", "bug":
			return true
		}
		return false
	}
	return false
}

// guardSedInPlace reports whether sed arguments request in-place editing
// (-i / -i.bak / --in-place / combined short clusters such as -Ei).
func guardSedInPlace(tokens []string) bool {
	skipNext := false
	for _, raw := range tokens[1:] {
		t := cleanShellWord(raw)
		if skipNext {
			skipNext = false
			continue
		}
		if t == "--" {
			return false
		}
		if t == "-e" || t == "-f" || t == "--expression" || t == "--file" {
			skipNext = true
			continue
		}
		if t == "--in-place" || strings.HasPrefix(t, "--in-place=") {
			return true
		}
		if strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "--") && len(t) > 1 {
			for _, c := range t[1:] {
				if c == 'i' {
					return true
				}
				if c == 'e' || c == 'f' {
					break
				}
			}
		}
	}
	return false
}

var guardUniqValueFlags = map[string]bool{
	"-f": true, "-s": true, "-w": true,
	"--skip-fields": true, "--skip-chars": true, "--check-chars": true,
}

var guardXxdValueFlags = map[string]bool{
	"-c": true, "-g": true, "-l": true, "-o": true, "-s": true, "-n": true,
	"--cols": true, "--groupsize": true, "--len": true, "--offset": true,
	"--seek": true, "--name": true,
}

// guardPositionalOutputPath returns the output file argument of commands that
// accept an optional second positional operand (uniq INPUT OUTPUT, xxd INFILE
// OUTFILE), or "" when only reads are requested.
func guardPositionalOutputPath(tokens []string, valueFlags map[string]bool) string {
	var positional []string
	afterDoubleDash := false
	for i := 1; i < len(tokens); i++ {
		t := cleanShellWord(tokens[i])
		if afterDoubleDash {
			positional = append(positional, t)
			continue
		}
		if t == "--" {
			afterDoubleDash = true
			continue
		}
		if strings.HasPrefix(t, "-") && t != "-" {
			if strings.HasPrefix(t, "--") {
				if !strings.Contains(t, "=") && valueFlags[t] && i+1 < len(tokens) {
					i++
				}
				continue
			}
			if len(t) == 2 && valueFlags[t] && i+1 < len(tokens) {
				i++
			}
			continue
		}
		positional = append(positional, t)
	}
	if len(positional) >= 2 {
		return positional[1]
	}
	return ""
}

func guardCommandWritesOutputFile(tokens []string) bool {
	for _, raw := range tokens[1:] {
		t := cleanShellWord(raw)
		if t == "-o" || t == "--output" || strings.HasPrefix(t, "--output=") ||
			(strings.HasPrefix(t, "-o") && len(t) > 2) {
			return true
		}
	}
	return false
}

// inferGuardSegmentEditPaths extracts likely modified file paths from a
// mutating shell segment for critical-frame preservation.
func inferGuardSegmentEditPaths(tokens []string) []string {
	if len(tokens) == 0 {
		return nil
	}
	cmd := strings.ToLower(cleanShellWord(tokens[0]))
	var out []string
	switch cmd {
	case "sed", "perl":
		inPlace := false
		if cmd == "sed" {
			inPlace = guardSedInPlace(tokens)
		}
		hasScriptFlag := false
		skipNext := false
		var args []string
		for _, raw := range tokens[1:] {
			t := cleanShellWord(raw)
			if skipNext {
				skipNext = false
				continue
			}
			if t == "-e" || t == "--expression" || t == "-f" || t == "--file" {
				hasScriptFlag = true
				skipNext = true
				continue
			}
			if cmd == "sed" && (t == "-i" || strings.HasPrefix(t, "-i.") || strings.HasPrefix(t, "--in-place")) {
				inPlace = true
				continue
			}
			if cmd == "perl" && (t == "-i" || strings.HasPrefix(t, "-i.") || strings.HasPrefix(t, "-pi")) {
				inPlace = true
				continue
			}
			if strings.HasPrefix(t, "-") {
				continue
			}
			args = append(args, t)
		}
		if inPlace {
			if !hasScriptFlag && len(args) > 0 {
				args = args[1:]
			}
			out = append(out, args...)
		}
	case "tee", "touch", "mkdir", "rm", "rmdir", "truncate", "unlink", "mv", "cp", "install", "ln":
		for _, raw := range tokens[1:] {
			t := cleanShellWord(raw)
			if strings.HasPrefix(t, "-") || t == "" {
				continue
			}
			out = append(out, t)
		}
	case "uniq":
		if p := guardPositionalOutputPath(tokens, guardUniqValueFlags); p != "" {
			out = append(out, p)
		}
	case "xxd":
		if p := guardPositionalOutputPath(tokens, guardXxdValueFlags); p != "" {
			out = append(out, p)
		}
	default:
		// Best-effort fallback: record path-like non-flag arguments from
		// otherwise unrecognised mutating segments (e.g. python patch.py).
		for _, raw := range tokens[1:] {
			t := cleanShellWord(raw)
			if t == "" || strings.HasPrefix(t, "-") {
				continue
			}
			if strings.ContainsAny(t, `/\`) || strings.Contains(t, ".") {
				out = append(out, t)
			}
		}
	}
	return out
}

func cleanShellWord(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '\'' && s[len(s)-1] == '\'') || (s[0] == '"' && s[len(s)-1] == '"') {
			s = s[1 : len(s)-1]
		}
	}
	return s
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
			if v, ok := args[k].(string); ok {
				paths = append(paths, parseGuardPatchPaths(v)...)
			}
		}
	}
	return paths
}

var (
	guardPatchHeaderRe = regexp.MustCompile(`(?m)^\*\*\*\s+(?:Add|Update|Delete|Move to)\s+File:\s*(.+?)\s*$`)
	guardPatchPlusRe   = regexp.MustCompile(`(?m)^\+\+\+\s+(?:[ab]/)?(.+?)\s*$`)
	guardPatchMinusRe  = regexp.MustCompile(`(?m)^---\s+(?:[ab]/)?(.+?)\s*$`)
)

func parseGuardPatchPaths(patch string) []string {
	var out []string
	seen := map[string]bool{}
	for _, re := range []*regexp.Regexp{guardPatchHeaderRe, guardPatchPlusRe, guardPatchMinusRe} {
		for _, m := range re.FindAllStringSubmatch(patch, -1) {
			p := strings.TrimSpace(m[1])
			if len(m) != 2 || p == "" || p == "/dev/null" || seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, p)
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
