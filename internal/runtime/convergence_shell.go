package runtime

import (
	"strings"
)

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
	tokens := splitGuardSegmentWords(text)
	for len(tokens) > 0 && looksLikeGuardEnvAssignment(tokens[0]) {
		tokens = tokens[1:]
	}
	return tokens
}

// splitGuardSegmentWords splits one shell segment on unquoted whitespace while
// preserving POSIX case labels (`pat)`) and function headers (`name()`).
// Used only for read/edit/verify phase heuristics; security decisions always
// go through security.AnalyzeCommand.
func splitGuardSegmentWords(text string) []string {
	var tokens []string
	var cur strings.Builder
	inToken := false
	var quote byte
	flush := func() {
		if inToken {
			tokens = append(tokens, cur.String())
			cur.Reset()
			inToken = false
		}
	}
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote != 0 {
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(text) {
				i++
				cur.WriteByte(text[i])
			}
			continue
		}
		if c == '\'' || c == '"' {
			inToken = true
			quote = c
			cur.WriteByte(c)
			continue
		}
		if c == '\\' && i+1 < len(text) {
			inToken = true
			cur.WriteByte(c)
			i++
			cur.WriteByte(text[i])
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			flush()
			continue
		}
		inToken = true
		cur.WriteByte(c)
	}
	flush()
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
