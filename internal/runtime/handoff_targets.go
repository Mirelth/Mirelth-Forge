package runtime

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

func handoffCanMutateWorkspace(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "write_file", "edit_file", "multi_edit", "apply_patch", "create_file", "delete_file",
		"move_file", "rename_file", "lsp_rename", "lsp_code_action",
		"bash", "run_code":
		return true
	}
	return false
}

func handoffCleanPatchPath(p string) string {
	p = strings.TrimSpace(p)
	if idx := strings.IndexByte(p, '\t'); idx >= 0 {
		p = strings.TrimSpace(p[:idx])
	}
	p = strings.Trim(p, `"`)
	if strings.HasPrefix(p, "a/") || strings.HasPrefix(p, "b/") {
		p = p[2:]
	}
	if p == "" || p == "/dev/null" {
		return ""
	}
	return p
}

func handoffPatchPaths(patch string) []string {
	var out []string
	for _, raw := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		var p string
		switch {
		case strings.HasPrefix(line, "+++ "):
			p = strings.TrimPrefix(line, "+++ ")
		case strings.HasPrefix(line, "--- "):
			p = strings.TrimPrefix(line, "--- ")
		case strings.HasPrefix(line, "*** Update File:"):
			p = strings.TrimPrefix(line, "*** Update File:")
		case strings.HasPrefix(line, "*** Add File:"):
			p = strings.TrimPrefix(line, "*** Add File:")
		case strings.HasPrefix(line, "*** Delete File:"):
			p = strings.TrimPrefix(line, "*** Delete File:")
		default:
			continue
		}
		if p = handoffCleanPatchPath(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

var (
	handoffRunCodeWriteDqRe  = regexp.MustCompile(`(?s)tools\.(write_file|edit_file)\s*\(\s*\{[^}]*?\b(path|file_path|filePath)\s*:\s*"([^"\n]+)"`)
	handoffRunCodeWriteSqRe  = regexp.MustCompile(`(?s)tools\.(write_file|edit_file)\s*\(\s*\{[^}]*?\b(path|file_path|filePath)\s*:\s*'([^'\n]+)'`)
	handoffRunCodeBashDqRe   = regexp.MustCompile(`(?s)tools\.bash\s*\(\s*\{[^}]*?\bcommand\s*:\s*"((\\.|[^"\\\n])*)"`)
	handoffRunCodeBashSqRe   = regexp.MustCompile(`(?s)tools\.bash\s*\(\s*\{[^}]*?\bcommand\s*:\s*'([^'\n]*)'`)
	handoffPythonOpenDqRe    = regexp.MustCompile(`(?s)\bopen\s*\(\s*"([^"\n]+)"\s*,\s*"[^"]*[wax+][^"]*"`)
	handoffPythonOpenSqRe    = regexp.MustCompile(`(?s)\bopen\s*\(\s*'([^'\n]+)'\s*,\s*'[^']*[wax+][^']*'`)
	handoffPythonOpenModeRe  = regexp.MustCompile(`(?s)\bopen\s*\(\s*["']([^"'\n]+)["']\s*,\s*mode\s*=\s*["'][^"']*[wax+][^"']*["']`)
	handoffPythonPathWriteRe = regexp.MustCompile(`(?s)\bPath\s*\(\s*["']([^"'\n]+)["']\s*\)\s*\.\s*write_(text|bytes)\s*\(`)
	handoffNodeWriteRe       = regexp.MustCompile(`(?s)\b(writeFileSync|writeFile|appendFileSync|appendFile|createWriteStream|unlinkSync|unlink)\s*\(\s*["']([^"'\n]+)["']`)
	handoffNodeTransferRe    = regexp.MustCompile(`(?s)\b(renameSync|rename|copyFileSync|copyFile)\s*\(\s*["'][^"'\n]+["']\s*,\s*["']([^"'\n]+)["']`)
)

func handoffUnescapeJS(s string) string {
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = strings.ReplaceAll(s, `\t`, "\t")
	s = strings.ReplaceAll(s, `\"`, `"`)
	s = strings.ReplaceAll(s, `\'`, `'`)
	s = strings.ReplaceAll(s, `\\`, `\`)
	return s
}

func handoffAppendMatches(dst []string, re *regexp.Regexp, src string, group int) []string {
	for _, m := range re.FindAllStringSubmatch(src, -1) {
		if group < len(m) && strings.TrimSpace(m[group]) != "" {
			dst = append(dst, m[group])
		}
	}
	return dst
}

func handoffRunCodeModifiedTargets(lang, code string) []string {
	return handoffRunCodeModifiedTargetsIn("", lang, code)
}

func handoffRunCodeModifiedTargetsIn(cwd, lang, code string) []string {
	if strings.TrimSpace(code) == "" {
		return nil
	}
	var out []string
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "", "javascript", "js", "typescript", "ts", "node", "nodejs":
		out = handoffAppendMatches(out, handoffRunCodeWriteDqRe, code, 3)
		out = handoffAppendMatches(out, handoffRunCodeWriteSqRe, code, 3)
		out = handoffAppendMatches(out, handoffNodeWriteRe, code, 2)
		out = handoffAppendMatches(out, handoffNodeTransferRe, code, 2)
		for _, m := range handoffRunCodeBashDqRe.FindAllStringSubmatch(code, -1) {
			out = append(out, handoffBashModifiedTargetsIn(cwd, handoffUnescapeJS(m[1]))...)
		}
		for _, m := range handoffRunCodeBashSqRe.FindAllStringSubmatch(code, -1) {
			out = append(out, handoffBashModifiedTargetsIn(cwd, m[1])...)
		}
	case "python", "py", "python3":
		out = handoffAppendMatches(out, handoffPythonOpenDqRe, code, 1)
		out = handoffAppendMatches(out, handoffPythonOpenSqRe, code, 1)
		out = handoffAppendMatches(out, handoffPythonOpenModeRe, code, 1)
		out = handoffAppendMatches(out, handoffPythonPathWriteRe, code, 1)
	case "bash", "sh", "shell":
		out = append(out, handoffBashModifiedTargetsIn(cwd, code)...)
	}
	return out
}

func handoffCleanShellPath(p string) string {
	p = strings.TrimSpace(strings.Trim(p, `"'`))
	if p == "" || p == "-" || p == "/dev/null" || p == "NUL" {
		return ""
	}
	if strings.HasPrefix(p, "&") || strings.HasPrefix(p, "$") || strings.HasPrefix(p, "#") || strings.HasPrefix(p, ">") || strings.HasPrefix(p, "<") {
		return ""
	}
	return p
}

// handoffBashRedirectionTargets scans unquoted shell redirection operators
// (> file, >> file, 2> file) without executing the command.
func handoffBashRedirectionTargets(cmd string) []string {
	var out []string
	var quote byte
	escaped := false
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if escaped {
			escaped = false
			continue
		}
		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch != '>' {
			continue
		}
		j := i + 1
		if j < len(cmd) && cmd[j] == '>' {
			j++
		}
		for j < len(cmd) && (cmd[j] == ' ' || cmd[j] == '\t') {
			j++
		}
		if j >= len(cmd) {
			break
		}
		if cmd[j] == '&' {
			// fd duplication such as >&1 / 2>&1: not a file target.
			i = j
			continue
		}
		start := j
		var tq byte
		for j < len(cmd) {
			c := cmd[j]
			if tq != 0 {
				if c == tq {
					tq = 0
				}
				j++
				continue
			}
			if c == '\'' || c == '"' {
				tq = c
				j++
				continue
			}
			if c == '\\' && j+1 < len(cmd) {
				j += 2
				continue
			}
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ';' || c == '&' || c == '|' || c == '<' || c == '>' || c == '(' || c == ')' {
				break
			}
			j++
		}
		if p := handoffCleanShellPath(cmd[start:j]); p != "" {
			out = append(out, p)
		}
		i = j - 1
	}
	return out
}

func handoffShellSegments(cmd string) []string {
	var segs []string
	var b strings.Builder
	var quote byte
	escaped := false
	flush := func() {
		if strings.TrimSpace(b.String()) != "" {
			segs = append(segs, b.String())
		}
		b.Reset()
	}
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if escaped {
			b.WriteByte(ch)
			escaped = false
			continue
		}
		if quote != 0 {
			b.WriteByte(ch)
			if ch == '\\' && quote == '"' {
				escaped = true
			} else if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			b.WriteByte(ch)
		case '\\':
			b.WriteByte(ch)
			escaped = true
		case '\n', '\r', ';', '|':
			flush()
		case '&':
			if i > 0 && (cmd[i-1] == '>' || cmd[i-1] == '<') {
				b.WriteByte(ch)
				continue
			}
			flush()
		default:
			b.WriteByte(ch)
		}
	}
	flush()
	return segs
}

func handoffShellTokens(seg string) []string {
	var toks []string
	var b strings.Builder
	var quote byte
	escaped, inTok := false, false
	for i := 0; i < len(seg); i++ {
		ch := seg[i]
		if escaped {
			b.WriteByte(ch)
			escaped = false
			inTok = true
			continue
		}
		if quote != 0 {
			if ch == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if ch == quote {
				quote = 0
				continue
			}
			b.WriteByte(ch)
			inTok = true
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			inTok = true
		case '\\':
			escaped = true
			inTok = true
		case ' ', '\t':
			if inTok {
				toks = append(toks, b.String())
				b.Reset()
				inTok = false
			}
		default:
			b.WriteByte(ch)
			inTok = true
		}
	}
	if inTok {
		toks = append(toks, b.String())
	}
	return toks
}

func handoffBaseCommand(tok string) string {
	tok = strings.Trim(tok, `"'`)
	if idx := strings.LastIndexAny(tok, `/\`); idx >= 0 {
		tok = tok[idx+1:]
	}
	tok = strings.ToLower(tok)
	return strings.TrimSuffix(tok, ".exe")
}

// handoffCommandArgs returns positional arguments while skipping options and
// the separate values consumed by options listed in valueOpts (for example
// `truncate -s 0 file` or `touch -d <date> file`).
func handoffCommandArgs(toks []string, valueOpts map[string]bool) []string {
	var out []string
	afterDash := false
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if afterDash {
			out = append(out, t)
			continue
		}
		if t == "--" {
			afterDash = true
			continue
		}
		if strings.HasPrefix(t, "-") && t != "-" {
			if valueOpts != nil && valueOpts[t] {
				i++
			}
			continue
		}
		out = append(out, t)
	}
	return out
}

func handoffHasShortFlag(args []string, flag byte) bool {
	for _, tok := range args {
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "--") || !strings.HasPrefix(tok, "-") || len(tok) < 2 {
			continue
		}
		for i := 1; i < len(tok); i++ {
			if tok[i] == flag {
				return true
			}
		}
	}
	return false
}

func handoffPatchFilePaths(cwd, patchPath string) []string {
	if strings.TrimSpace(cwd) == "" || strings.TrimSpace(patchPath) == "" || patchPath == "-" {
		return nil
	}
	abs, err := security.ResolveWithin(cwd, patchPath)
	if err != nil {
		return nil
	}
	info, err := os.Stat(abs)
	if err != nil || info.IsDir() || info.Size() > 256*1024 {
		return nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return nil
	}
	return handoffPatchPaths(string(data))
}

func handoffGitSubcommand(args []string) (string, []string, bool) {
	for i := 0; i < len(args); i++ {
		t := args[i]
		if t == "--" {
			continue
		}
		if strings.HasPrefix(t, "-") {
			switch t {
			case "-C", "-c", "--git-dir", "--work-tree", "--namespace":
				i++
			}
			continue
		}
		return t, args[i+1:], true
	}
	return "", nil, false
}

func handoffGitApplyTargets(cwd string, args []string) []string {
	for _, t := range args {
		switch t {
		case "--check", "--stat", "--numstat", "--summary", "--name-only", "--name-status", "--shortstat", "--verify":
			return nil
		}
	}
	valueOpts := map[string]bool{
		"-p": true, "--strip": true, "--directory": true, "--exclude": true, "--include": true, "--whitespace": true,
	}
	files := handoffCommandArgs(args, valueOpts)
	var out []string
	for _, f := range files {
		out = append(out, handoffPatchFilePaths(cwd, f)...)
	}
	return out
}

func handoffGoModifiedTargets(toks []string) []string {
	for i := 1; i < len(toks); i++ {
		if toks[i] == "mod" && i+1 < len(toks) && toks[i+1] == "tidy" {
			return []string{"go.mod", "go.sum"}
		}
		if toks[i] == "get" {
			return []string{"go.mod", "go.sum"}
		}
		if toks[i] == "work" && i+1 < len(toks) && toks[i+1] == "sync" {
			return []string{"go.work", "go.work.sum"}
		}
	}
	return nil
}

func handoffContactSedTargets(args []string) []string {
	return handoffSedTargets(args)
}

func handoffPerlTargets(args []string) []string {
	inPlace := false
	scriptNext := false
	scriptConsumed := false
	var files []string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "" {
			continue
		}
		if tok == "--" {
			files = append(files, args[i+1:]...)
			break
		}
		if scriptNext {
			scriptNext = false
			scriptConsumed = true
			continue
		}
		if tok == "-e" || tok == "-E" {
			scriptNext = true
			continue
		}
		if strings.HasPrefix(tok, "--") {
			if strings.HasPrefix(tok, "--in-place") {
				inPlace = true
			}
			continue
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			flags := tok[1:]
			for idx := 0; idx < len(flags); idx++ {
				switch flags[idx] {
				case 'i':
					inPlace = true
				case 'e', 'E':
					scriptNext = true
				case 'I', 'M', 'm':
					if idx == len(flags)-1 {
						i++
					}
				}
			}
			continue
		}
		if !scriptConsumed {
			scriptConsumed = true
			continue
		}
		files = append(files, tok)
	}
	if !inPlace {
		return nil
	}
	return files
}

func handoffSedTargets(args []string) []string {
	inPlace := false
	hasScriptOpt := false
	scriptConsumed := false
	var files []string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "" {
			continue
		}
		switch {
		case tok == "--":
			files = append(files, args[i+1:]...)
			i = len(args)
		case tok == "--in-place" || strings.HasPrefix(tok, "--in-place="):
			inPlace = true
		case tok == "-e" || tok == "--expression" || tok == "-f" || tok == "--file":
			hasScriptOpt = true
			i++
		case strings.HasPrefix(tok, "-e") && len(tok) > 2:
			hasScriptOpt = true
		case strings.HasPrefix(tok, "-f") && len(tok) > 2:
			hasScriptOpt = true
		case strings.HasPrefix(tok, "--expression=") || strings.HasPrefix(tok, "--file="):
			hasScriptOpt = true
		case strings.HasPrefix(tok, "-") && tok != "-":
			if !strings.HasPrefix(tok, "--") {
				for _, r := range tok[1:] {
					if r == 'i' {
						inPlace = true
					}
					if r == 'e' || r == 'f' {
						break
					}
				}
			}
		default:
			if !hasScriptOpt && !scriptConsumed {
				scriptConsumed = true
				continue
			}
			files = append(files, tok)
		}
	}
	if !inPlace {
		return nil
	}
	return files
}

// handoffBashModifiedTargets extracts file paths that common mutating shell
// commands touch (redirections, sed/perl -i, gofmt/goimports -w, git apply, go
// mod tidy/get, tee, cp/mv/install, touch/rm/truncate).
func handoffBashModifiedTargets(cmd string) []string {
	return handoffBashModifiedTargetsIn("", cmd)
}

func handoffBashModifiedTargetsIn(cwd, cmd string) []string {
	if strings.TrimSpace(cmd) == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		p := handoffCleanShellPath(raw)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, p := range handoffBashRedirectionTargets(cmd) {
		add(p)
	}
	for _, seg := range handoffShellSegments(cmd) {
		toks := handoffShellTokens(seg)
		if len(toks) == 0 {
			continue
		}
		for _, t := range toks {
			if strings.HasPrefix(t, "--output=") {
				add(strings.TrimPrefix(t, "--output="))
			}
		}
		switch handoffBaseCommand(toks[0]) {
		case "sed":
			for _, f := range handoffSedTargets(toks[1:]) {
				add(f)
			}
		case "perl":
			for _, f := range handoffPerlTargets(toks[1:]) {
				add(f)
			}
		case "gofmt", "goimports":
			if handoffHasShortFlag(toks[1:], 'w') {
				valueOpts := map[string]bool{"-r": true, "--rewrite": true, "-local": true, "-srcdir": true}
				for _, t := range handoffCommandArgs(toks[1:], valueOpts) {
					add(t)
				}
			}
		case "tee":
			for _, t := range handoffCommandArgs(toks[1:], nil) {
				add(t)
			}
		case "cp", "mv", "install":
			valueOpts := map[string]bool{"-t": true, "--target-directory": true, "-S": true, "--suffix": true}
			args := handoffCommandArgs(toks[1:], valueOpts)
			if len(args) >= 1 {
				add(args[len(args)-1])
			}
		case "touch":
			valueOpts := map[string]bool{"-d": true, "--date": true, "-r": true, "--reference": true, "-t": true}
			for _, t := range handoffCommandArgs(toks[1:], valueOpts) {
				add(t)
			}
		case "truncate":
			valueOpts := map[string]bool{"-s": true, "--size": true, "-r": true, "--reference": true}
			for _, t := range handoffCommandArgs(toks[1:], valueOpts) {
				add(t)
			}
		case "rm":
			for _, t := range handoffCommandArgs(toks[1:], nil) {
				add(t)
			}
		case "git":
			if sub, rest, ok := handoffGitSubcommand(toks[1:]); ok && sub == "apply" {
				for _, p := range handoffGitApplyTargets(cwd, rest) {
					add(p)
				}
			}
		case "go":
			for _, p := range handoffGoModifiedTargets(toks) {
				add(p)
			}
		}
	}
	return out
}

func handoffModifiedTargets(name, rawArgs string) []string {
	return handoffModifiedTargetsIn("", name, rawArgs)
}

func handoffModifiedTargetsIn(cwd, name, rawArgs string) []string {
	var out []string
	var args map[string]any
	if json.Unmarshal([]byte(rawArgs), &args) != nil {
		return out
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bash":
		if cmd, _ := args["command"].(string); strings.TrimSpace(cmd) != "" {
			out = append(out, handoffBashModifiedTargetsIn(cwd, cmd)...)
		}
	case "run_code":
		code, _ := args["code"].(string)
		lang, _ := args["language"].(string)
		out = append(out, handoffRunCodeModifiedTargetsIn(cwd, lang, code)...)
	}
	for _, key := range []string{"path", "file_path", "filePath", "file", "target_file", "from", "to"} {
		if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	for _, key := range []string{"patch", "diff"} {
		if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
			out = append(out, handoffPatchPaths(v)...)
		}
	}
	return out
}
