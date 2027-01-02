package security

import (
	"runtime"
	"strings"
	"unicode"
)

type CommandAnalysis struct {
	HasOperators bool
	Tokens       []string
}

func analyzePosix(command string) CommandAnalysis {
	var tokens []string
	var cur strings.Builder
	hasToken := false
	var quote byte
	operators := false
	flush := func() {
		if hasToken {
			tokens = append(tokens, cur.String())
		}
		cur.Reset()
		hasToken = false
	}

	for i := 0; i < len(command); i++ {
		c := command[i]
		if c == '\\' && quote != '\'' {
			if i+1 < len(command) && (command[i+1] == '\n' || command[i+1] == '\r') {
				operators = true
			}
			i++
			if i < len(command) {
				cur.WriteByte(command[i])
				hasToken = true
			}
			continue
		}
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			} else {
				cur.WriteByte(c)
				hasToken = true
			}
			continue
		}
		if quote == '"' {
			if c == '`' || (c == '$' && i+1 < len(command) && isVarOrSub(command[i+1])) {
				operators = true
			}
			if c == '"' {
				quote = 0
			} else {
				cur.WriteByte(c)
				hasToken = true
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			hasToken = true
			continue
		}
		if strings.ContainsRune(";|&<>`\n\r", rune(c)) {
			operators = true
			continue
		}
		if c == '$' && i+1 < len(command) && isVarOrSub(command[i+1]) {
			operators = true
			continue
		}
		if unicode.IsSpace(rune(c)) {
			flush()
			continue
		}
		cur.WriteByte(c)
		hasToken = true
	}
	flush()
	if quote != 0 {
		operators = true
	}
	return CommandAnalysis{HasOperators: operators, Tokens: tokens}
}

func isVarOrSub(b byte) bool {
	return b == '(' || b == '{' || b == '_' || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func analyzeCmd(command string) CommandAnalysis {
	var tokens []string
	var cur strings.Builder
	hasToken := false
	inQuote := false
	operators := false
	flush := func() {
		if hasToken {
			tokens = append(tokens, cur.String())
		}
		cur.Reset()
		hasToken = false
	}

	for i := 0; i < len(command); i++ {
		c := command[i]
		if c == '"' {
			inQuote = !inQuote
			hasToken = true
			continue
		}
		if c == '^' {
			operators = true
			i++
			if i < len(command) {
				cur.WriteByte(command[i])
				hasToken = true
			}
			continue
		}
		if c == '%' && strings.IndexByte(command[i+1:], '%') >= 0 {
			operators = true
			continue
		}
		if !inQuote && strings.ContainsRune(";|&<>()\n\r", rune(c)) {
			operators = true
			continue
		}
		if c == '!' && strings.IndexByte(command[i+1:], '!') >= 0 {
			operators = true
			continue
		}
		if unicode.IsSpace(rune(c)) && !inQuote {
			flush()
			continue
		}
		cur.WriteByte(c)
		hasToken = true
	}
	flush()
	if inQuote {
		operators = true
	}
	return CommandAnalysis{HasOperators: operators, Tokens: tokens}
}

func AnalyzeCommand(command, goos string) CommandAnalysis {
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos == "windows" {
		return analyzeCmd(command)
	}
	return analyzePosix(command)
}

var gitGlobalWithValue = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true, "--namespace": true, "--exec-path": true,
}

var gitGlobalFlags = map[string]bool{
	"--no-pager": true, "--paginate": true, "-p": true, "--bare": true, "--no-replace-objects": true,
	"--literal-pathspecs": true, "--noglob-pathspecs": true, "--icase-pathspecs": true, "--no-optional-locks": true,
}

func GitSubcommand(tokens []string) (string, []string) {
	i := 1
	for i < len(tokens) {
		t := tokens[i]
		if gitGlobalWithValue[t] {
			i += 2
			continue
		}
		if strings.HasPrefix(t, "--") && strings.Contains(t, "=") {
			name := t[:strings.Index(t, "=")]
			if gitGlobalWithValue[name] {
				i++
				continue
			}
		}
		if gitGlobalFlags[t] {
			i++
			continue
		}
		break
	}
	if i >= len(tokens) {
		return "", nil
	}
	return tokens[i], tokens[i+1:]
}

func isGitWriteOption(t string) bool {
	return t == "--output" || strings.HasPrefix(t, "--output=") ||
		t == "--ext-diff" || t == "--textconv" ||
		t == "--open-files-in-pager" || strings.HasPrefix(t, "--open-files-in-pager=") ||
		strings.HasPrefix(t, "-O")
}

func hasUnsafeGitGlobalOption(tokens []string) bool {
	for i := 1; i < len(tokens); i++ {
		t := tokens[i]
		if t == "-c" || t == "--config-env" || strings.HasPrefix(t, "--config-env=") || (strings.HasPrefix(t, "-c") && len(t) > 2) {
			return true
		}
		if gitGlobalWithValue[t] {
			i++
			continue
		}
		if strings.HasPrefix(t, "--") && strings.Contains(t, "=") {
			name := t[:strings.Index(t, "=")]
			if gitGlobalWithValue[name] {
				continue
			}
		}
		if gitGlobalFlags[t] {
			continue
		}
		break
	}
	return false
}

func GitCommandReadOnly(tokens []string) bool {
	if hasUnsafeGitGlobalOption(tokens) {
		return false
	}
	sub, rest := GitSubcommand(tokens)
	switch sub {
	case "status", "diff", "log", "show", "blame", "shortlog":
		for _, t := range rest {
			if isGitWriteOption(t) {
				return false
			}
		}
		return true
	case "rev-parse", "ls-files", "ls-tree", "describe", "cat-file", "for-each-ref":
		return true
	case "reflog":
		action := "show"
		for _, t := range rest {
			if !strings.HasPrefix(t, "-") {
				action = t
				break
			}
		}
		return action == "show" || action == "exists"
	case "branch", "tag":
		listValueFlags := map[string]bool{
			"--contains": true, "--no-contains": true, "--merged": true, "--no-merged": true,
			"--points-at": true, "--sort": true, "--format": true, "--color": true,
		}
		listMode := false
		for i, t := range rest {
			if !strings.HasPrefix(t, "-") {
				if listMode {
					continue
				}
				if i > 0 && listValueFlags[rest[i-1]] {
					continue
				}
				return false
			}
			if t == "--list" || t == "-l" {
				listMode = true
				continue
			}
			if t == "--show-current" || t == "-v" || t == "-vv" || t == "-a" || t == "-r" ||
				t == "--all" || t == "--remotes" || t == "--verbose" || t == "--no-color" || t == "--color" ||
				listValueFlags[t] ||
				strings.HasPrefix(t, "--sort=") || strings.HasPrefix(t, "--format=") || strings.HasPrefix(t, "--color=") ||
				strings.HasPrefix(t, "--contains=") || strings.HasPrefix(t, "--no-contains=") ||
				strings.HasPrefix(t, "--merged=") || strings.HasPrefix(t, "--no-merged=") ||
				strings.HasPrefix(t, "--points-at=") {
				continue
			}
			return false
		}
		return true
	default:
		return false
	}
}

var findMutating = map[string]bool{
	"-delete": true, "-exec": true, "-execdir": true, "-ok": true, "-okdir": true,
	"-fprint": true, "-fprint0": true, "-fprintf": true, "-fls": true,
}

func shortClusterHas(token, flags string) bool {
	if len(token) <= 1 || token[0] != '-' || token[1] == '-' {
		return false
	}
	return strings.ContainsAny(token[1:], flags)
}

func ReadOnlyCommand(tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	first := tokens[0]
	switch first {
	case "git":
		return GitCommandReadOnly(tokens)
	case "find":
		for _, t := range tokens[1:] {
			if findMutating[t] {
				return false
			}
		}
		return true
	case "fd":
		for _, t := range tokens[1:] {
			if t == "--exec" || strings.HasPrefix(t, "--exec=") ||
				t == "--exec-batch" || strings.HasPrefix(t, "--exec-batch=") ||
				shortClusterHas(t, "xX") {
				return false
			}
		}
		return true
	case "rg":
		for _, t := range tokens[1:] {
			if t == "--pre" || strings.HasPrefix(t, "--pre=") ||
				t == "--hostname-bin" || strings.HasPrefix(t, "--hostname-bin=") {
				return false
			}
		}
		return true
	case "date":
		for _, t := range tokens[1:] {
			if t == "--set" || strings.HasPrefix(t, "--set=") || (strings.HasPrefix(t, "-s") && !strings.HasPrefix(t, "--")) {
				return false
			}
		}
		return true
	case "ls", "cat", "head", "tail", "wc", "pwd", "which", "echo", "stat", "file", "du", "df", "whoami", "uname":
		return true
	default:
		return false
	}
}

func pathArgWithinCwd(arg, cwd string) bool {
	if arg == "" || arg == "-" {
		return true
	}
	if strings.HasPrefix(arg, "~") || strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, `\`) {
		return false
	}
	if len(arg) >= 2 && ((arg[0] >= 'A' && arg[0] <= 'Z') || (arg[0] >= 'a' && arg[0] <= 'z')) && arg[1] == ':' {
		return false
	}
	if strings.Contains(arg, "..") {
		return false
	}
	if cwd == "" {
		return true
	}
	_, err := ResolveWithin(cwd, arg)
	return err == nil
}

func gitPathsWithinCwd(tokens []string, cwd string) bool {
	if hasUnsafeGitGlobalOption(tokens) {
		return false
	}
	i := 1
	for i < len(tokens) {
		t := tokens[i]
		if t == "-C" || t == "--git-dir" || t == "--work-tree" {
			if i+1 >= len(tokens) || !pathArgWithinCwd(tokens[i+1], cwd) {
				return false
			}
			i += 2
			continue
		}
		if gitGlobalWithValue[t] {
			i += 2
			continue
		}
		if strings.HasPrefix(t, "--") && strings.Contains(t, "=") {
			name, val, _ := strings.Cut(t, "=")
			if name == "--git-dir" || name == "--work-tree" {
				if !pathArgWithinCwd(val, cwd) {
					return false
				}
			}
			if gitGlobalWithValue[name] {
				i++
				continue
			}
		}
		if gitGlobalFlags[t] {
			i++
			continue
		}
		break
	}
	if i >= len(tokens) {
		return true
	}
	// Inspect subcommand arguments for --no-index, --pathspec-from-file, or escaping paths.
	rest := tokens[i+1:]
	for j := 0; j < len(rest); j++ {
		arg := rest[j]
		if arg == "--no-index" {
			return false
		}
		if arg == "--pathspec-from-file" || arg == "--file" {
			if j+1 >= len(rest) || !pathArgWithinCwd(rest[j+1], cwd) {
				return false
			}
			j++
			continue
		}
		if strings.HasPrefix(arg, "--pathspec-from-file=") || strings.HasPrefix(arg, "--file=") {
			_, val, _ := strings.Cut(arg, "=")
			if !pathArgWithinCwd(val, cwd) {
				return false
			}
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		// Check both plain paths and rev:path (e.g. HEAD:../secret)
		check := arg
		if colon := strings.IndexByte(arg, ':'); colon > 0 {
			check = arg[colon+1:]
		}
		if check != "" && (strings.Contains(check, "..") || strings.HasPrefix(check, "~") || strings.HasPrefix(check, "/") || strings.HasPrefix(check, `\`) || !pathArgWithinCwd(check, cwd)) {
			return false
		}
	}
	return true
}

func isPathReadingFlag(first, flag string) bool {
	switch flag {
	case "-f", "--file", "--ignore-file", "-files0-from", "--files0-from", "--exclude-from", "--path":
		return true
	case "-m", "--magic-file":
		return first == "file"
	}
	return false
}

func isNonPathValueFlag(first, flag string) bool {
	switch first {
	case "rg":
		switch flag {
		case "-e", "--regexp", "-g", "--glob", "--iglob", "-t", "--type", "-T", "--type-not",
			"-m", "--max-count", "-A", "--after-context", "-B", "--before-context", "-C", "--context",
			"-j", "--threads", "--max-depth", "--max-filesize", "--encoding", "-E", "--color":
			return true
		}
	case "fd":
		switch flag {
		case "-e", "--extension", "-E", "--exclude", "-t", "--type", "-d", "--max-depth", "--min-depth", "-S", "--size", "-c", "--color":
			return true
		}
	case "head", "tail":
		return flag == "-n" || flag == "--lines" || flag == "-c" || flag == "--bytes"
	case "find":
		switch flag {
		case "-name", "-iname", "-type", "-maxdepth", "-mindepth", "-size", "-perm", "-user", "-group", "-mtime", "-ctime", "-atime", "-regex", "-iregex":
			return true
		}
	}
	return false
}

func ReadOnlyCommandInCwd(tokens []string, cwd string) bool {
	if !ReadOnlyCommand(tokens) {
		return false
	}
	first := tokens[0]
	switch first {
	case "git":
		return gitPathsWithinCwd(tokens, cwd)
	case "ls", "cat", "head", "tail", "wc", "stat", "file", "du", "find", "fd", "rg":
		hasExplicitPattern := false
		patternConsumed := false
		expectPathNext := false
		skipNonPathNext := false
		afterDoubleDash := false

		checkPositional := func(arg string) bool {
			if (first == "rg" || first == "fd") && !hasExplicitPattern && !patternConsumed {
				patternConsumed = true
				return true
			}
			return pathArgWithinCwd(arg, cwd)
		}

		for _, t := range tokens[1:] {
			if expectPathNext {
				expectPathNext = false
				if !pathArgWithinCwd(t, cwd) {
					return false
				}
				continue
			}
			if skipNonPathNext {
				skipNonPathNext = false
				continue
			}
			if afterDoubleDash {
				if !checkPositional(t) {
					return false
				}
				continue
			}
			if t == "--" {
				afterDoubleDash = true
				continue
			}
			if strings.HasPrefix(t, "-") && len(t) > 1 {
				if strings.Contains(t, "=") {
					name, val, _ := strings.Cut(t, "=")
					if isPathReadingFlag(first, name) {
						if !pathArgWithinCwd(val, cwd) {
							return false
						}
						if first == "rg" && (name == "-f" || name == "--file") {
							hasExplicitPattern = true
						}
					} else if first == "rg" && (name == "-e" || name == "--regexp") {
						hasExplicitPattern = true
					}
					continue
				}
				if isPathReadingFlag(first, t) {
					expectPathNext = true
					if first == "rg" && (t == "-f" || t == "--file") {
						hasExplicitPattern = true
					}
					continue
				}
				if isNonPathValueFlag(first, t) {
					skipNonPathNext = true
					if (first == "rg" || first == "fd") && (t == "-e" || t == "--regexp") && first == "rg" {
						hasExplicitPattern = true
					}
					continue
				}
				if strings.HasPrefix(t, "-f") && len(t) > 2 && first != "find" {
					if !pathArgWithinCwd(t[2:], cwd) {
						return false
					}
					if first == "rg" {
						hasExplicitPattern = true
					}
					continue
				}
				continue
			}
			if !checkPositional(t) {
				return false
			}
		}
		return true
	default:
		return true
	}
}

func BashReadOnlyInCwd(command, cwd string) bool {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return false
	}
	a := AnalyzeCommand(trimmed, runtime.GOOS)
	if a.HasOperators {
		return false
	}
	return ReadOnlyCommandInCwd(a.Tokens, cwd)
}

func BashNeedsSnapshot(command string) bool {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return false
	}
	a := AnalyzeCommand(trimmed, runtime.GOOS)
	if a.HasOperators {
		return true
	}
	return !ReadOnlyCommand(a.Tokens)
}
