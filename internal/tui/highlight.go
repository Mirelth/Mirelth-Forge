package tui

import (
	"strings"
	"unicode"
)

var langKeywords = map[string]map[string]bool{
	"go": {
		"package": true, "import": true, "func": true, "return": true, "if": true, "else": true,
		"for": true, "range": true, "switch": true, "case": true, "default": true, "type": true,
		"struct": true, "interface": true, "map": true, "chan": true, "go": true, "defer": true,
		"select": true, "var": true, "const": true, "break": true, "continue": true, "nil": true,
		"true": true, "false": true, "make": true, "len": true, "append": true, "error": true,
	},
	"ts": {
		"import": true, "export": true, "from": true, "function": true, "return": true, "const": true,
		"let": true, "var": true, "if": true, "else": true, "for": true, "of": true, "in": true,
		"async": true, "await": true, "type": true, "interface": true, "class": true, "extends": true,
		"implements": true, "new": true, "try": true, "catch": true, "throw": true, "true": true,
		"false": true, "null": true, "undefined": true,
	},
	"py": {
		"def": true, "class": true, "return": true, "if": true, "elif": true, "else": true,
		"for": true, "while": true, "in": true, "not": true, "and": true, "or": true, "import": true,
		"from": true, "as": true, "with": true, "try": true, "except": true, "finally": true,
		"raise": true, "async": true, "await": true, "yield": true, "None": true, "True": true, "False": true,
	},
	"rs": {
		"fn": true, "let": true, "mut": true, "pub": true, "use": true, "mod": true, "struct": true,
		"enum": true, "impl": true, "trait": true, "for": true, "in": true, "if": true, "else": true,
		"match": true, "return": true, "async": true, "await": true, "where": true, "self": true,
		"Self": true, "Some": true, "None": true, "Ok": true, "Err": true, "true": true, "false": true,
	},
	"sh": {
		"if": true, "then": true, "else": true, "elif": true, "fi": true, "for": true, "do": true,
		"done": true, "case": true, "esac": true, "export": true, "local": true, "function": true,
		"return": true, "exit": true, "echo": true, "true": true, "false": true,
	},
	"sql": {
		"SELECT": true, "FROM": true, "WHERE": true, "INSERT": true, "INTO": true, "VALUES": true,
		"UPDATE": true, "SET": true, "DELETE": true, "JOIN": true, "LEFT": true, "ON": true,
		"GROUP": true, "BY": true, "ORDER": true, "LIMIT": true, "CREATE": true, "TABLE": true,
		"select": true, "from": true, "where": true, "insert": true, "update": true, "delete": true,
	},
}

func normalizeLang(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "go", "golang":
		return "go"
	case "ts", "tsx", "js", "jsx", "typescript", "javascript", "mjs", "cjs":
		return "ts"
	case "py", "python":
		return "py"
	case "rs", "rust":
		return "rs"
	case "sh", "bash", "zsh", "shell":
		return "sh"
	case "sql":
		return "sql"
	case "json":
		return "json"
	case "yaml", "yml":
		return "yaml"
	case "diff", "patch":
		return "diff"
	default:
		return strings.ToLower(strings.TrimSpace(lang))
	}
}

// HighlightCodeLine applies pure-Go syntax coloring for terminal code blocks.
// Diff/patch lines preserve classic red/green ANSI markers.
func HighlightCodeLine(line, lang string) string {
	norm := normalizeLang(lang)
	if norm == "diff" || norm == "" && (strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") || strings.HasPrefix(line, "@@")) {
		switch {
		case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---"):
			return "\x1b[1m" + line + "\x1b[0m"
		case strings.HasPrefix(line, "+"):
			return "\x1b[32m" + line + "\x1b[0m"
		case strings.HasPrefix(line, "-"):
			return "\x1b[31m" + line + "\x1b[0m"
		case strings.HasPrefix(line, "@@"):
			return "\x1b[36m" + line + "\x1b[0m"
		}
	}

	kw := langKeywords[norm]
	if norm == "json" {
		return highlightJSONLine(line)
	}

	var out strings.Builder
	rs := []rune(line)
	n := len(rs)
	for i := 0; i < n; {
		c := rs[i]
		// Line comments
		if c == '/' && i+1 < n && rs[i+1] == '/' {
			out.WriteString("\x1b[90m" + string(rs[i:]) + "\x1b[0m")
			break
		}
		if c == '#' && (norm == "py" || norm == "sh" || norm == "yaml" || norm == "") {
			out.WriteString("\x1b[90m" + string(rs[i:]) + "\x1b[0m")
			break
		}
		if c == '-' && i+1 < n && rs[i+1] == '-' && norm == "sql" {
			out.WriteString("\x1b[90m" + string(rs[i:]) + "\x1b[0m")
			break
		}
		// Strings
		if c == '"' || c == '\'' || c == '`' {
			q := c
			j := i + 1
			for j < n {
				if rs[j] == '\\' && q != '`' && j+1 < n {
					j += 2
					continue
				}
				if rs[j] == q {
					j++
					break
				}
				j++
			}
			out.WriteString("\x1b[38;2;152;195;121m" + string(rs[i:j]) + "\x1b[0m")
			i = j
			continue
		}
		// Numbers
		if unicode.IsDigit(c) && (i == 0 || !isIdentRune(rs[i-1])) {
			j := i + 1
			for j < n && (unicode.IsDigit(rs[j]) || rs[j] == '.' || rs[j] == '_' || rs[j] == 'x' || (rs[j] >= 'a' && rs[j] <= 'f') || (rs[j] >= 'A' && rs[j] <= 'F')) {
				j++
			}
			out.WriteString("\x1b[38;2;209;154;102m" + string(rs[i:j]) + "\x1b[0m")
			i = j
			continue
		}
		// Identifiers / keywords
		if isIdentStart(c) {
			j := i + 1
			for j < n && isIdentRune(rs[j]) {
				j++
			}
			word := string(rs[i:j])
			if kw != nil && kw[word] {
				out.WriteString("\x1b[38;2;198;120;221m" + word + "\x1b[0m")
			} else if unicode.IsUpper(rs[i]) && len(word) > 1 {
				out.WriteString("\x1b[38;2;229;192;123m" + word + "\x1b[0m")
			} else {
				out.WriteString("\x1b[38;2;220;225;235m" + word + "\x1b[0m")
			}
			i = j
			continue
		}
		out.WriteRune(c)
		i++
	}
	return out.String()
}

func highlightJSONLine(line string) string {
	var out strings.Builder
	rs := []rune(line)
	n := len(rs)
	for i := 0; i < n; {
		c := rs[i]
		if c == '"' {
			j := i + 1
			for j < n {
				if rs[j] == '\\' && j+1 < n {
					j += 2
					continue
				}
				if rs[j] == '"' {
					j++
					break
				}
				j++
			}
			k := j
			for k < n && unicode.IsSpace(rs[k]) {
				k++
			}
			if k < n && rs[k] == ':' {
				out.WriteString("\x1b[36m" + string(rs[i:j]) + "\x1b[0m")
			} else {
				out.WriteString("\x1b[38;2;152;195;121m" + string(rs[i:j]) + "\x1b[0m")
			}
			i = j
			continue
		}
		if unicode.IsDigit(c) || (c == '-' && i+1 < n && unicode.IsDigit(rs[i+1])) {
			j := i + 1
			for j < n && (unicode.IsDigit(rs[j]) || rs[j] == '.') {
				j++
			}
			out.WriteString("\x1b[38;2;209;154;102m" + string(rs[i:j]) + "\x1b[0m")
			i = j
			continue
		}
		out.WriteRune(c)
		i++
	}
	return out.String()
}

func isIdentStart(r rune) bool { return r == '_' || unicode.IsLetter(r) }
func isIdentRune(r rune) bool  { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
