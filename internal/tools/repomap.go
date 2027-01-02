package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const (
	repoMapDefaultMaxLines   = 200
	repoMapMaxLinesLimit     = 600
	repoMapMaxSymbolsPerFile = 24
	repoMapScanWorkers       = 32
	repoMapMaxFileBytes      = 256 * 1024
)

type repoMapSymbol struct {
	Name      string
	Kind      string
	StartLine int
	EndLine   int
}

type repoMapFile struct {
	rel     string // path relative to cwd
	group   string // first path segment relative to scan root
	syms    []repoMapSymbol
	idents  map[string]struct{} // identifier tokens for cross-file reference edges
	imports []string            // raw import/include specifiers
}

// repoMapLang identifies a supported source language.
type repoMapLang int

const (
	langUnknown repoMapLang = iota
	langGo
	langTSJS
	langRust
	langPython
	langJava
	langC
	langPony
)

func repoMapLangForPath(path string) repoMapLang {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return langGo
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".mts", ".cts":
		return langTSJS
	case ".rs":
		return langRust
	case ".py", ".pyi":
		return langPython
	case ".java":
		return langJava
	case ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".hxx", ".ino":
		return langC
	case ".pony":
		return langPony
	}
	return langUnknown
}

// One combined matcher per language keeps the 10k-file scan to a single regex
// evaluation per top-level line.
var (
	goDeclRe       = regexp.MustCompile(`^(?:func\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)|type\s+([A-Za-z_]\w*)\b|(const|var)\s+([A-Za-z_]\w*)\b)`)
	goGroupStartRe = regexp.MustCompile(`^(const|var|type)\s*\(`)
	goIdentRe      = regexp.MustCompile(`^([A-Za-z_]\w*)\b`)
	tsDeclRe       = regexp.MustCompile(`^(?:async\s+)?(?:function\s*\*?\s*([A-Za-z_$][\w$]*)|(?:abstract\s+)?class\s+([A-Za-z_$][\w$]*)|interface\s+([A-Za-z_$][\w$]*)|type\s+([A-Za-z_$][\w$]*)|(?:const\s+)?enum\s+([A-Za-z_$][\w$]*)|(?:const|let|var)\s+([A-Za-z_$][\w$]*)|namespace\s+([A-Za-z_$][\w$]*))`)
	rustDeclRe     = regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?(?:extern\s+"[^"]*"\s+)?(?:const\s+)?(?:fn\s+([A-Za-z_]\w*)|(struct|enum|trait|union|mod|type|const|static)\s+([A-Za-z_]\w*)|macro_rules!\s+([A-Za-z_]\w*)|impl(?:<[^>]*>)?\s+(?:[A-Za-z_]\w*(?:::[A-Za-z_]\w*)*\s+for\s+)?([A-Za-z_]\w*))`)
	pyDeclRe       = regexp.MustCompile(`^(?:async\s+)?def\s+([A-Za-z_]\w*)\s*\(|^class\s+([A-Za-z_]\w*)\b`)
	javaDeclRe     = regexp.MustCompile(`^(?:class|interface|record|enum)\s+([A-Za-z_$][\w$]*)\b`)
	cTypeDeclRe    = regexp.MustCompile(`^(?:typedef\s+)?(?:class|struct|union)\s+([A-Za-z_]\w*)\b|^enum\s+(?:class\s+|struct\s+)?([A-Za-z_]\w*)\b`)
	cNamespaceRe   = regexp.MustCompile(`^namespace\s+([A-Za-z_]\w*(?:::[A-Za-z_]\w*)*)?`)
	cUsingRe       = regexp.MustCompile(`^using\s+([A-Za-z_]\w*)\s*=`)
	ponyTypeRe     = regexp.MustCompile(`^(actor|class|primitive|struct|trait|interface)\s+([A-Za-z_]\w*)|^type\s+([A-Za-z_]\w*)\s+is\b`)
	ponyMemberRe   = regexp.MustCompile(`^(fun|be|new)\s+(?:(?:iso|trn|ref|val|box|tag|bare|recover)\s+)?([A-Za-z_]\w*)`)
	javaAnnRe      = regexp.MustCompile(`^@[A-Za-z_$][\w$.]*(?:\([^)]*\))?\s*`)
	cTemplateRe    = regexp.MustCompile(`^template\s*<`)
	externCRe      = regexp.MustCompile(`^extern\s+"C"`)
	cFuncNameRe    = regexp.MustCompile(`([A-Za-z_]\w*(?:::[A-Za-z_]\w*)*)\s*\((?:[^()]|\([^()]*\))*\)\s*(?:const\s*)?(?:noexcept(?:\([^)]*\))?\s*)?(?:override\s*)?(?:final\s*)?(?::.*)?\{`)
	tsMethodRe     = regexp.MustCompile(`^(?:(?:public|private|protected|static|async|readonly|override|abstract|get|set|declare)\s+)*([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*\([^;{}]*\)\s*(?::[^{]+)?\{`)
	rustMethodRe   = regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?(?:const\s+)?fn\s+([A-Za-z_]\w*)`)
	javaMethodRe   = regexp.MustCompile(`^(?:(?:public|private|protected|static|final|abstract|synchronized|native|default|strictfp)\s+)*(?:<[^>]+>\s+)?(?:[A-Za-z_$][\w$<>\[\],.?]*\s+)+([A-Za-z_$][\w$]*)\s*\([^;{}]*\)\s*(?:throws[^{]+)?\{`)
)

func leadingGoIdent(line string) string {
	if m := goIdentRe.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

var cControlKeywords = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "return": true,
	"sizeof": true, "catch": true, "do": true, "else": true, "case": true,
	"namespace": true, "using": true, "operator": true, "new": true, "delete": true,
}

func splitSourceLines(raw string) []string {
	raw = strings.TrimPrefix(raw, "\ufeff")
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	lines := strings.Split(raw, "\n")
	// A trailing newline produces one empty sentinel line; drop it so line
	// ranges match editor line counts.
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	return lines
}

type braceScanState struct {
	blockComment bool
	rawString    bool
}

// braceDelta returns the net `{`/`}` balance of one line while ignoring
// comments and string literals.
func braceDelta(line string, st *braceScanState) int {
	delta, _, _ := scanBraceCounts(line, st)
	return delta
}

// scanBraceCounts returns the net brace balance plus whether any opening or
// closing brace token was seen, ignoring comments and string literals.
func scanBraceCounts(line string, st *braceScanState) (delta int, sawOpen, sawClose bool) {
	for i := 0; i < len(line); i++ {
		c := line[i]
		if st.rawString {
			if c == '`' {
				st.rawString = false
			}
			continue
		}
		if st.blockComment {
			if c == '*' && i+1 < len(line) && line[i+1] == '/' {
				st.blockComment = false
				i++
			}
			continue
		}
		switch c {
		case '/':
			if i+1 < len(line) && line[i+1] == '/' {
				return delta, sawOpen, sawClose
			}
			if i+1 < len(line) && line[i+1] == '*' {
				st.blockComment = true
				i++
			}
		case '`':
			st.rawString = true
		case '"':
			i = skipQuoted(line, i, '"')
		case '\'':
			// Char literal (e.g. '{'); lifetime tokens like `'a` fall through.
			if end, ok := charLiteralEnd(line, i); ok {
				i = end
			}
		case '{':
			delta++
			sawOpen = true
		case '}':
			delta--
			sawClose = true
		}
	}
	return delta, sawOpen, sawClose
}

func skipQuoted(line string, start int, quote byte) int {
	for i := start + 1; i < len(line); i++ {
		if line[i] == '\\' {
			i++
			continue
		}
		if line[i] == quote {
			return i
		}
	}
	return len(line)
}

func charLiteralEnd(line string, start int) (int, bool) {
	if start+2 < len(line) && line[start+1] != '\\' && line[start+1] != '\'' && line[start+2] == '\'' {
		return start + 2, true
	}
	if start+3 < len(line) && line[start+1] == '\\' && line[start+3] == '\'' {
		return start + 3, true
	}
	return start, false
}

func braceDepthBefore(lines []string) ([]int, []bool) {
	depths := make([]int, len(lines))
	opaque := make([]bool, len(lines))
	st := braceScanState{}
	depth := 0
	for i, line := range lines {
		depths[i] = depth
		opaque[i] = st.blockComment || st.rawString
		depth += braceDelta(line, &st)
		if depth < 0 {
			depth = 0
		}
	}
	return depths, opaque
}

// findDeclEnd locates the last line of a declaration by brace matching.
//   - A block that opens and closes on the start line ends on the start line.
//   - A block that opens on the start line runs until its brace balance returns
//     to zero (or EOF), so long declarations keep their real end line.
//   - A brace-less declaration (e.g. `type ID string`, `const Max = 1`) ends on
//     the start line unless it is visibly continued (unclosed parens/brackets,
//     continuation suffix, or a block opener on the next significant line).
//   - Only genuinely continued declarations use the 16-line grace window while
//     searching for their opening brace.
func findDeclEnd(lines []string, braceStartLine int) int {
	if braceStartLine >= len(lines) {
		return len(lines) - 1
	}
	st := &braceScanState{}
	delta, sawOpen, sawClose := scanBraceCounts(lines[braceStartLine], st)
	if sawOpen {
		if delta <= 0 && sawClose {
			return braceStartLine
		}
		if delta > 0 {
			return scanBraceSpanEnd(lines, braceStartLine, delta, st)
		}
	}
	if !declLooksContinued(lines, braceStartLine) {
		return braceStartLine
	}
	openGraceLimit := braceStartLine + 16
	for i := braceStartLine + 1; i < len(lines); i++ {
		if i > openGraceLimit {
			return braceStartLine
		}
		d, opened, closed := scanBraceCounts(lines[i], st)
		if opened {
			if d <= 0 && closed {
				return i
			}
			if d > 0 {
				return scanBraceSpanEnd(lines, i, d, st)
			}
		}
		if strings.HasSuffix(strings.TrimSpace(stripLineComment(lines[i])), ";") {
			return i
		}
	}
	return braceStartLine
}

func scanBraceSpanEnd(lines []string, from, balance int, st *braceScanState) int {
	for i := from + 1; i < len(lines); i++ {
		d := braceDelta(lines[i], st)
		balance += d
		if balance <= 0 {
			return i
		}
	}
	return len(lines) - 1
}

// declLooksContinued reports whether a brace-less declaration line continues
// onto following lines (multi-line signature, Allman opener, base clause, ...).
func declLooksContinued(lines []string, startLine int) bool {
	line := strings.TrimSpace(stripLineComment(lines[startLine]))
	if line == "" {
		return false
	}
	if delimiterUnclosed(lines[startLine]) {
		return true
	}
	for _, suf := range []string{",", "=>", "->", "=", "|", "&", "+", "\\", ":", "("} {
		if strings.HasSuffix(line, suf) {
			return true
		}
	}
	for j := startLine + 1; j < len(lines); j++ {
		next := strings.TrimSpace(stripLineComment(lines[j]))
		if next == "" || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/*") || strings.HasPrefix(next, "*") {
			continue
		}
		if strings.HasPrefix(next, "{") || wordPrefix(next, "extends") ||
			wordPrefix(next, "implements") || wordPrefix(next, "where") ||
			strings.HasPrefix(next, ":") {
			return true
		}
		break
	}
	return false
}

// wordPrefix reports whether s starts with keyword followed by a word boundary
// (whitespace, brace, or end of line).
func wordPrefix(s, keyword string) bool {
	if !strings.HasPrefix(s, keyword) {
		return false
	}
	if len(s) == len(keyword) {
		return true
	}
	switch s[len(keyword)] {
	case ' ', '\t', '{', '(', ':', '<':
		return true
	}
	return false
}

// delimiterUnclosed reports an unmatched opening paren or bracket on one line,
// ignoring comments and string literals.
func delimiterUnclosed(line string) bool {
	st := &braceScanState{}
	paren, bracket := 0, 0
	for i := 0; i < len(line); i++ {
		c := line[i]
		if st.rawString {
			if c == '`' {
				st.rawString = false
			}
			continue
		}
		if st.blockComment {
			if c == '*' && i+1 < len(line) && line[i+1] == '/' {
				st.blockComment = false
				i++
			}
			continue
		}
		switch c {
		case '/':
			if i+1 < len(line) && line[i+1] == '/' {
				return paren > 0 || bracket > 0
			}
			if i+1 < len(line) && line[i+1] == '*' {
				st.blockComment = true
				i++
			}
		case '`':
			st.rawString = true
		case '"':
			i = skipQuoted(line, i, '"')
		case '\'':
			if end, ok := charLiteralEnd(line, i); ok {
				i = end
			}
		case '(':
			paren++
		case ')':
			paren--
		case '[':
			bracket++
		case ']':
			bracket--
		}
	}
	return paren > 0 || bracket > 0
}

func stripLineComment(line string) string {
	if idx := strings.Index(line, "//"); idx >= 0 {
		return line[:idx]
	}
	return line
}

func clipEnd(lines []string, start, end int) int {
	if len(lines) == 0 {
		return 0
	}
	if end >= len(lines) {
		end = len(lines) - 1
	}
	if end < start {
		end = start
	}
	if start >= len(lines) {
		start = len(lines) - 1
	}
	return end
}

func extractBraceSymbols(lines []string, lang repoMapLang) []repoMapSymbol {
	depths, opaque := braceDepthBefore(lines)
	var cAllowed []bool
	if lang == langC {
		cAllowed = cNamespaceScope(lines)
	}
	var syms []repoMapSymbol
	seen := map[string]bool{}
	add := func(name, kind string, startLine, braceLine int) {
		key := name + "\x00" + kind
		if name == "" || seen[key] || len(syms) >= repoMapMaxSymbolsPerFile {
			return
		}
		seen[key] = true
		end := findDeclEnd(lines, braceLine)
		syms = append(syms, repoMapSymbol{Name: name, Kind: kind, StartLine: startLine + 1, EndLine: clipEnd(lines, startLine, end) + 1})
	}
	goGroupKind := "" // active Go `const (` / `var (` / `type (` group
	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if opaque[i] {
			continue
		}
		if trimmed == "" {
			continue
		}
		depth := depths[i]
		if lang == langGo && i > 0 && goGroupKind != "" {
			if strings.HasPrefix(trimmed, ")") {
				goGroupKind = ""
				continue
			}
			if depth == 0 && !strings.HasPrefix(trimmed, "//") && !strings.HasPrefix(trimmed, "/*") {
				if name := leadingGoIdent(trimmed); name != "" {
					add(name, goGroupKind, i, i)
				}
			}
			continue
		}
		// Methods inside classes/structs/impl blocks (depth 1) for languages
		// whose top-level declarations are only extracted at depth 0.
		if depth == 1 && lang != langGo && lang != langPony {
			switch lang {
			case langTSJS:
				if m := tsMethodRe.FindStringSubmatch(trimmed); m != nil {
					if m[1] != "constructor" && !cControlKeywords[strings.ToLower(m[1])] {
						add(m[1], "method", i, i)
					}
				}
			case langRust:
				if m := rustMethodRe.FindStringSubmatch(trimmed); m != nil {
					add(m[1], "method", i, i)
				}
			case langJava:
				if m := javaMethodRe.FindStringSubmatch(trimmed); m != nil {
					name := m[1]
					if name != "if" && name != "for" && name != "while" && name != "switch" && name != "catch" {
						add(name, "method", i, i)
					}
				}
			case langC:
				if !cAllowed[i] && !strings.HasPrefix(trimmed, "#") {
					if name, ok := matchCFunction(trimmed); ok {
						add(name, "method", i, i)
					}
				}
			}
		}
		switch lang {
		case langGo:
			if depth != 0 {
				continue
			}
			if m := goGroupStartRe.FindStringSubmatch(trimmed); m != nil {
				goGroupKind = m[1]
				continue
			}
			if m := goDeclRe.FindStringSubmatch(trimmed); m != nil {
				switch {
				case m[1] != "":
					add(m[1], "func", i, i)
				case m[2] != "":
					add(m[2], "type", i, i)
				case m[4] != "":
					add(m[4], m[3], i, i)
				}
			}
		case langTSJS:
			if depth != 0 {
				continue
			}
			line := stripTSModifiers(trimmed)
			if m := tsDeclRe.FindStringSubmatch(line); m != nil {
				for k := 1; k < len(m); k++ {
					if m[k] != "" {
						kind := tsDeclKind(k)
						add(m[k], kind, i, i)
						break
					}
				}
			}
		case langRust:
			if depth != 0 {
				continue
			}
			if m := rustDeclRe.FindStringSubmatch(trimmed); m != nil {
				switch {
				case m[1] != "":
					add(m[1], "fn", i, i)
				case m[3] != "":
					add(m[3], m[2], i, i)
				case m[4] != "":
					add(m[4], "macro", i, i)
				case m[5] != "":
					add(m[5], "impl", i, i)
				}
			}
		case langJava:
			if depth != 0 {
				continue
			}
			line := stripJavaAnnotations(trimmed)
			if m := javaDeclRe.FindStringSubmatch(line); m != nil {
				add(m[1], m[0][:strings.IndexAny(m[0], " \t")], i, i)
			}
		case langC:
			if !cAllowed[i] {
				continue
			}
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			if cTemplateRe.MatchString(trimmed) {
				if rest := cTemplateTail(trimmed); rest != "" {
					if name, kind, ok := matchCDeclaration(rest); ok {
						add(name, kind, i, i)
					} else if name, ok := matchCFunction(rest); ok {
						add(name, "func", i, i)
					}
					continue
				}
				// Template prefix shares the range with the declaration on the
				// following non-empty line.
				j := i + 1
				for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
					j++
				}
				if j < len(lines) {
					next := strings.TrimSpace(lines[j])
					if name, kind, ok := matchCDeclaration(next); ok {
						add(name, kind, i, j)
					} else if name, ok := matchCFunction(next); ok {
						add(name, "func", i, j)
					}
					continue
				}
			}
			if name, kind, ok := matchCDeclaration(trimmed); ok {
				add(name, kind, i, i)
				continue
			}
			if m := cUsingRe.FindStringSubmatch(trimmed); m != nil {
				add(m[1], "using", i, i)
				continue
			}
			if name, ok := matchCFunction(trimmed); ok {
				add(name, "func", i, i)
			}
		case langPony:
			// Pony is indentation-scoped and extracted separately.
			continue
		}
	}
	return syms
}

// extractPonySymbols extracts Pony top-level types (actor/class/primitive/
// struct/trait/interface/type alias) and their direct members (fun/be/new),
// which are indentation-scoped rather than brace-scoped.
func extractPonySymbols(lines []string) []repoMapSymbol {
	var syms []repoMapSymbol
	seen := map[string]bool{}
	typeIndent := -1
	memberIndent := -1
	add := func(name, kind string, startLine, indent int) {
		key := name + "\x00" + kind
		if name == "" || seen[key] || len(syms) >= repoMapMaxSymbolsPerFile {
			return
		}
		seen[key] = true
		end := pythonBlockEnd(lines, startLine, indent)
		if end < startLine {
			end = startLine
		}
		syms = append(syms, repoMapSymbol{Name: name, Kind: kind, StartLine: startLine + 1, EndLine: clipEnd(lines, startLine, end) + 1})
	}
	for i, raw := range lines {
		line := strings.TrimRight(raw, " \t")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") {
			continue
		}
		indent := repoMapIndent(line)
		if indent == 0 {
			typeIndent = -1
			memberIndent = -1
			if m := ponyTypeRe.FindStringSubmatch(trimmed); m != nil {
				if m[2] != "" {
					add(m[2], m[1], i, 0)
					if m[1] != "type" {
						typeIndent = 0
					}
				} else if m[3] != "" {
					add(m[3], "type", i, 0)
				}
			}
			continue
		}
		if typeIndent != 0 {
			continue
		}
		if memberIndent < 0 || indent < memberIndent {
			memberIndent = indent
		}
		if indent != memberIndent {
			continue
		}
		if m := ponyMemberRe.FindStringSubmatch(trimmed); m != nil {
			add(m[2], m[1], i, indent)
		}
	}
	return syms
}

func tsDeclKind(group int) string {
	switch group {
	case 1:
		return "function"
	case 2:
		return "class"
	case 3:
		return "interface"
	case 4:
		return "type"
	case 5:
		return "enum"
	case 6:
		return "var"
	case 7:
		return "namespace"
	}
	return "decl"
}

func stripTSModifiers(line string) string {
	for _, prefix := range []string{"export ", "default ", "declare "} {
		for strings.HasPrefix(line, prefix) {
			line = strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	return line
}

func stripJavaAnnotations(line string) string {
	for strings.HasPrefix(line, "@") {
		loc := javaAnnRe.FindStringIndex(line)
		if loc == nil || loc[1] == 0 {
			break
		}
		line = strings.TrimSpace(line[loc[1]:])
	}
	// Allow modifier prefixes such as `public final`, `public abstract`.
	for {
		idx := strings.IndexAny(line, " \t")
		if idx <= 0 {
			break
		}
		word := line[:idx]
		switch word {
		case "public", "protected", "private", "abstract", "final", "static", "sealed", "non-sealed", "strictfp", "default":
			line = strings.TrimSpace(line[idx:])
		default:
			return line
		}
	}
	return line
}

func matchCDeclaration(line string) (name, kind string, ok bool) {
	line = stripCModifiers(line)
	if m := cTypeDeclRe.FindStringSubmatch(line); m != nil {
		if m[1] != "" {
			kind = "class"
			rest := line
			if strings.HasPrefix(rest, "typedef ") {
				rest = strings.TrimSpace(strings.TrimPrefix(rest, "typedef"))
			}
			if strings.HasPrefix(rest, "struct ") {
				kind = "struct"
			} else if strings.HasPrefix(rest, "union ") {
				kind = "union"
			}
			return m[1], kind, true
		}
		return m[2], "enum", true
	}
	if m := cNamespaceRe.FindStringSubmatch(line); m != nil {
		if m[1] != "" {
			return m[1], "namespace", true
		}
		return "(anonymous)", "namespace", true
	}
	return "", "", false
}

// cTemplateTail returns the declaration text following the template parameter
// list when template and declaration share one line, or "" otherwise.
func cTemplateTail(line string) string {
	depth := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '<':
			depth++
		case '>':
			depth--
			if depth == 0 {
				return strings.TrimSpace(line[i+1:])
			}
		}
	}
	return ""
}

// cNamespaceScope reports for each line whether it is directly at file scope or
// inside namespace blocks only, so declarations nested in a namespace count as
// top-level while class/function members do not.
func cNamespaceScope(lines []string) []bool {
	allowed := make([]bool, len(lines))
	stack := make([]byte, 0, 8)
	st := braceScanState{}
	pendingLabel := byte(0)
	for i, line := range lines {
		opaque := st.blockComment || st.rawString
		ok := true
		for _, b := range stack {
			if b != 'n' {
				ok = false
				break
			}
		}
		allowed[i] = ok
		trimmed := strings.TrimSpace(stripLineComment(line))
		label := byte(0)
		if !opaque && trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			if pendingLabel != 0 {
				if strings.HasPrefix(trimmed, "{") {
					label = pendingLabel
				}
				pendingLabel = 0
			}
			if loc := externCRe.FindStringIndex(trimmed); loc != nil {
				rest := strings.TrimSpace(trimmed[loc[1]:])
				switch {
				case rest == "":
					pendingLabel = 'n'
				case strings.HasPrefix(rest, "{"):
					label = 'n'
				default:
					if _, kind, isDecl := matchCDeclaration(rest); isDecl {
						label = 't'
						if kind == "namespace" {
							label = 'n'
						}
					} else if _, isFn := matchCFunction(rest); isFn {
						label = 'f'
					}
				}
			} else if label == 0 {
				if _, kind, isDecl := matchCDeclaration(trimmed); isDecl {
					label = 't'
					if kind == "namespace" {
						label = 'n'
					}
				} else if _, isFn := matchCFunction(trimmed); isFn {
					label = 'f'
				}
			}
			// Allman-style `namespace demo` + next-line `{`: carry the scope
			// label forward so the following line's opener inherits it.
			if label == 'n' && !strings.Contains(trimmed, "{") {
				pendingLabel = 'n'
				label = 0
			}
		}
		labelUsed := false
		for j := 0; j < len(line); j++ {
			c := line[j]
			if st.rawString {
				if c == '`' {
					st.rawString = false
				}
				continue
			}
			if st.blockComment {
				if c == '*' && j+1 < len(line) && line[j+1] == '/' {
					st.blockComment = false
					j++
				}
				continue
			}
			switch c {
			case '/':
				if j+1 < len(line) && line[j+1] == '/' {
					j = len(line)
				} else if j+1 < len(line) && line[j+1] == '*' {
					st.blockComment = true
					j++
				}
			case '"':
				j = skipQuoted(line, j, '"')
			case '\'':
				if end, ok := charLiteralEnd(line, j); ok {
					j = end
				}
			case '{':
				push := byte('o')
				if !labelUsed && label != 0 {
					push = label
					labelUsed = true
				}
				stack = append(stack, push)
			case '}':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
		}
	}
	return allowed
}

func stripCModifiers(line string) string {
	for {
		line = strings.TrimSpace(line)
		if loc := externCRe.FindStringIndex(line); loc != nil && loc[0] == 0 {
			line = strings.TrimSpace(line[loc[1]:])
			continue
		}
		idx := strings.IndexAny(line, " \t")
		if idx <= 0 {
			break
		}
		word := line[:idx]
		switch word {
		case "inline", "static", "extern", "virtual", "constexpr", "explicit", "friend":
			line = strings.TrimSpace(line[idx:])
		default:
			return line
		}
	}
	return line
}

func matchCFunction(line string) (string, bool) {
	line = stripCModifiers(line)
	m := cFuncNameRe.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	name := m[1]
	base := name
	if idx := strings.LastIndex(name, "::"); idx >= 0 {
		base = name[idx+2:]
	}
	if cControlKeywords[base] || base == "" {
		return "", false
	}
	return name, true
}

func extractPythonSymbols(lines []string) []repoMapSymbol {
	var syms []repoMapSymbol
	seen := map[string]bool{}
	pendingDecorator := -1
	for i, raw := range lines {
		line := strings.TrimRight(raw, " \t")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := repoMapIndent(line)
		if indent == 0 && strings.HasPrefix(trimmed, "@") {
			if pendingDecorator < 0 {
				pendingDecorator = i
			}
			continue
		}
		startLine := i
		if indent == 0 && pendingDecorator >= 0 {
			startLine = pendingDecorator
		} else if indent > 0 {
			pendingDecorator = -1
		}
		if indent == 0 {
			if m := pyDeclRe.FindStringSubmatch(trimmed); m != nil {
				name, kind := m[1], "def"
				if name == "" {
					name, kind = m[2], "class"
				}
				if name != "" && !seen[name] && len(syms) < repoMapMaxSymbolsPerFile {
					seen[name] = true
					end := pythonBlockEnd(lines, i, 0)
					syms = append(syms, repoMapSymbol{Name: name, Kind: kind, StartLine: startLine + 1, EndLine: end + 1})
				}
			}
		}
		pendingDecorator = -1
	}
	// Direct methods/nested classes inside top-level classes.
	classes := append([]repoMapSymbol(nil), syms...)
	for _, cls := range classes {
		if cls.Kind != "class" || len(syms) >= repoMapMaxSymbolsPerFile {
			continue
		}
		bodyIndent := -1
		for i := cls.StartLine - 1; i < cls.EndLine && i < len(lines); i++ {
			line := strings.TrimRight(lines[i], " \t")
			trimmed := strings.TrimSpace(line)
			if i == cls.StartLine-1 || trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			indent := repoMapIndent(line)
			if indent == 0 {
				break
			}
			if bodyIndent < 0 {
				bodyIndent = indent
			}
			if indent != bodyIndent {
				continue
			}
			startLine := i
			if i > cls.StartLine-1 && strings.HasPrefix(strings.TrimSpace(lines[i-1]), "@") && repoMapIndent(lines[i-1]) == bodyIndent {
				startLine = i - 1
			}
			if m := pyDeclRe.FindStringSubmatch(trimmed); m != nil {
				name, kind := m[1], "method"
				if name == "" {
					name, kind = m[2], "class"
				}
				if name == "" || seen[name] || len(syms) >= repoMapMaxSymbolsPerFile {
					continue
				}
				seen[name] = true
				end := pythonBlockEnd(lines, i, bodyIndent)
				syms = append(syms, repoMapSymbol{Name: name, Kind: kind, StartLine: startLine + 1, EndLine: clipEnd(lines, startLine, end) + 1})
			}
		}
	}
	return syms
}

func repoMapIndent(line string) int {
	n := 0
	for n < len(line) {
		switch line[n] {
		case ' ':
			n++
		case '\t':
			n += 4
		default:
			return n
		}
	}
	return n
}

// pythonBlockEnd returns the last line belonging to the indented block started
// at startLine (indent baseIndent); trailing blank lines are excluded.
func pythonBlockEnd(lines []string, startLine, baseIndent int) int {
	end := startLine
	for i := startLine + 1; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], " \t")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if repoMapIndent(line) <= baseIndent {
			break
		}
		end = i
	}
	return end
}

// extractSymbols returns top-level declarations with 1-based inclusive line
// ranges for the languages supported by repo_map v2.
func extractSymbols(path string, raw []byte) []repoMapSymbol {
	lang := repoMapLangForPath(path)
	if lang == langUnknown {
		return nil
	}
	lines := splitSourceLines(string(raw))
	if len(lines) == 0 {
		return nil
	}
	switch lang {
	case langPython:
		return extractPythonSymbols(lines)
	case langPony:
		return extractPonySymbols(lines)
	default:
		return extractBraceSymbols(lines, lang)
	}
}

func renderRepoSymbol(s repoMapSymbol) string {
	if s.StartLine == s.EndLine {
		return fmt.Sprintf("%s:%d", s.Name, s.StartLine)
	}
	return fmt.Sprintf("%s:%d-%d", s.Name, s.StartLine, s.EndLine)
}

func formatRepoMapEntry(f repoMapFile, syms []repoMapSymbol) string {
	if len(syms) == 0 {
		return f.rel
	}
	parts := make([]string, 0, len(syms))
	for _, s := range syms {
		parts = append(parts, renderRepoSymbol(s))
	}
	return f.rel + ": " + strings.Join(parts, ", ")
}

// repoMapOptions are the normalized arguments for repo_map v2.
type repoMapOptions struct {
	path     string
	query    string
	limit    int
	maxLines int
	depth    int
}

func scanRepoMap(cwd, start string, opts repoMapOptions) (files []repoMapFile, scanned int) {
	var paths []struct {
		abs string
		rel string // relative to start
	}
	var pruneDir func(rel string) bool
	if opts.depth > 0 {
		pruneDir = func(rel string) bool {
			// Directory rel contains files one slash deeper; prune directories
			// whose files would all exceed the requested depth.
			return strings.Count(rel, "/") >= opts.depth-1
		}
	}
	walkRepoPruned(start, pruneDir, func(abs, rel string) {
		if opts.depth > 0 && strings.Count(rel, "/") >= opts.depth {
			return
		}
		if repoMapLangForPath(abs) == langUnknown {
			return
		}
		paths = append(paths, struct {
			abs string
			rel string
		}{abs, rel})
	})
	if len(paths) == 0 {
		return nil, 0
	}
	// Scan file contents concurrently; results are placed by index so the
	// output stays deterministic regardless of worker completion order.
	results := make([]repoMapFile, len(paths))
	ok := make([]bool, len(paths))
	workers := runtime.NumCPU() * 2
	if workers > repoMapScanWorkers {
		workers = repoMapScanWorkers
	}
	if workers < 1 {
		workers = 1
	}
	if workers > len(paths) {
		workers = len(paths)
	}
	jobs := make(chan int, len(paths))
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				p := paths[idx]
				f, err := os.Open(p.abs)
				if err != nil {
					continue
				}
				info, serr := f.Stat()
				if serr != nil || info.IsDir() || info.Size() > repoMapMaxFileBytes {
					f.Close()
					continue
				}
				// Bound the read even if the file grows between stat and read.
				raw, rerr := io.ReadAll(io.LimitReader(f, repoMapMaxFileBytes+1))
				f.Close()
				if rerr != nil || len(raw) > repoMapMaxFileBytes || security.IsBinary(raw) {
					continue
				}
				disp := security.RelativeDisplay(cwd, p.abs)
				top := "."
				if slash := strings.IndexByte(p.rel, '/'); slash >= 0 {
					top = p.rel[:slash]
				}
				results[idx] = repoMapFile{
					rel:     disp,
					group:   top,
					syms:    extractSymbols(p.abs, raw),
					idents:  repoMapIdents(raw),
					imports: repoMapImportSpecs(p.abs, raw),
				}
				ok[idx] = true
			}
		}()
	}
	wg.Wait()
	files = make([]repoMapFile, 0, len(paths))
	for i := range results {
		if ok[i] {
			files = append(files, results[i])
			scanned++
		}
	}
	return files, scanned
}

func renderRepoMap(cwd string, opts repoMapOptions, files []repoMapFile, scanned int) string {
	query := strings.ToLower(strings.TrimSpace(opts.query))
	scores := repoMapImportance(files)
	candidates := make([]repoMapCandidate, 0, len(files))
	matchedSyms := 0
	for i, f := range files {
		syms := f.syms
		score := scores[i]
		if query != "" {
			pathMatch := strings.Contains(strings.ToLower(f.rel), query)
			var filtered []repoMapSymbol
			for _, s := range syms {
				if strings.Contains(strings.ToLower(s.Name), query) {
					filtered = append(filtered, s)
				}
			}
			matchedSyms += len(filtered)
			if pathMatch {
				// Path match keeps the file's declarations; symbol-only matches
				// are narrowed to the declarations that matched.
				score += 1.0
			} else if len(filtered) > 0 {
				syms = filtered
				score += 0.75*float64(len(filtered)) + 0.25
			} else {
				continue
			}
		}
		candidates = append(candidates, repoMapCandidate{file: f, syms: syms, score: score})
	}
	sortRepoMapCandidates(candidates)
	listed := len(candidates)
	if opts.limit > 0 && len(candidates) > opts.limit {
		candidates = candidates[:opts.limit]
		listed = len(candidates)
	}
	type groupBucket struct {
		name     string
		entries  []string
		topScore float64
	}
	groupMap := map[string]*groupBucket{}
	var groupOrder []string
	for _, c := range candidates {
		name := c.file.group
		b, ok := groupMap[name]
		if !ok {
			b = &groupBucket{name: name, topScore: c.score}
			groupMap[name] = b
			groupOrder = append(groupOrder, name)
		}
		if c.score > b.topScore {
			b.topScore = c.score
		}
		b.entries = append(b.entries, formatRepoMapEntry(c.file, c.syms))
	}
	sort.SliceStable(groupOrder, func(i, j int) bool {
		a, b := groupMap[groupOrder[i]], groupMap[groupOrder[j]]
		if a.topScore != b.topScore {
			return a.topScore > b.topScore
		}
		return a.name < b.name
	})
	var lines []string
	truncated := false
	for _, name := range groupOrder {
		if len(lines) >= opts.maxLines {
			truncated = true
			break
		}
		lines = append(lines, name+"/")
		for _, e := range groupMap[name].entries {
			if len(lines) >= opts.maxLines {
				truncated = true
				break
			}
			lines = append(lines, "  "+e)
		}
		if truncated {
			break
		}
	}
	if len(lines) == 0 {
		if query != "" {
			return fmt.Sprintf("没有匹配 %q 的路径或符号（扫描 %d 个文件）", opts.query, scanned)
		}
		return "没有可扫描的文件"
	}
	out := strings.Join(lines, "\n")
	out += fmt.Sprintf("\n\n扫描 %d 个文件", scanned)
	if opts.limit > 0 && len(files) > opts.limit {
		out += fmt.Sprintf("，列出 %d 个", listed)
	}
	if query != "" {
		out += fmt.Sprintf("，匹配符号 %d 个", matchedSyms)
	}
	if truncated {
		out += fmt.Sprintf("（已按 max_lines=%d 截断，可增大至 %d）", opts.maxLines, repoMapMaxLinesLimit)
	}
	return out
}

func newRepoMapTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "repo_map",
		desc:     "生成仓库结构与顶层符号/方法轮廓（Go/TS/JS/Rust/Python/Java/C/C++/Pony），按引用重要度排序并带行号范围。何时用：新仓库首轮探索、定位高被引核心符号、决定接下来 grep/read 的目标。何时不用：已知精确文件或行时直接 read_file；找所有匹配内容用 grep；只列目录用 list_dir。反例：不要对整个大仓直接逐个 read_file 霰弹探索（应先 repo_map → grep → read_file）。",
		readOnly: true,
		params: json.RawMessage(`{"type":"object","properties":{
			"path":{"type":"string","description":"要扫描的子目录（相对工作区）"},
			"query":{"type":"string","description":"按路径或符号名（不区分大小写）过滤"},
			"max_lines":{"type":"integer","description":"输出最大行数，默认 200，上限 600"},
			"depth":{"type":"integer","minimum":0,"description":"最大目录深度：1 只含当前目录文件，2 含一层子目录，0 为不限"},
			"limit":{"type":"integer","description":"结果最多列出的文件数，默认 600，上限 2000（扫描统计仍覆盖整个目录）"}
		},"additionalProperties":false}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			opts := repoMapOptions{
				path:     ".",
				limit:    intArg(args, "limit", 600),
				maxLines: intArg(args, "max_lines", repoMapDefaultMaxLines),
				depth:    intArg(args, "depth", 0),
			}
			if p, _ := strArg(args, "path"); strings.TrimSpace(p) != "" {
				opts.path = strings.TrimSpace(p)
			}
			opts.query, _ = strArg(args, "query")
			if opts.limit < 1 {
				opts.limit = 1
			} else if opts.limit > 2000 {
				opts.limit = 2000
			}
			if opts.maxLines < 1 {
				opts.maxLines = 1
			} else if opts.maxLines > repoMapMaxLinesLimit {
				opts.maxLines = repoMapMaxLinesLimit
			}
			if opts.depth < 0 {
				opts.depth = 0
			}
			start, err := security.ResolveWithin(cwd, opts.path)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			info, err := os.Stat(start)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if !info.IsDir() {
				return synth.NewToolErrorResult("path 必须是目录：" + opts.path), nil
			}
			files, scanned := scanRepoMap(cwd, start, opts)
			return synth.NewToolResult(renderRepoMap(cwd, opts, files, scanned)), nil
		},
	}
}
