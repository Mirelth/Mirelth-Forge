package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// Session-wide budget for tool results that reach the model. read_file and
// read_tool_output enforce their own pagination and are exempt.
const (
	toolOutputMaxChars     = 50_000
	toolOutputMaxLineChars = 2_000
	toolOutputHeadBytes    = 4_000
	toolOutputTailBytes    = 1_000
)

// OutputStore persists oversized tool outputs under <dataDir>/tool-outputs/
// so agents never lose full build/test logs while keeping context windows compact.
type OutputStore struct {
	mu     sync.Mutex
	dir    string
	seq    int
	files  map[string]string
	hashes map[string]string
}

func NewOutputStore(dataDir string) *OutputStore {
	dir := ""
	if dataDir != "" {
		dir = filepath.Join(dataDir, "tool-outputs")
	}
	return &OutputStore{
		dir:    dir,
		files:  map[string]string{},
		hashes: map[string]string{},
	}
}

// SnapshotFiles returns a copy of the ID -> file path map for session persistence.
func (s *OutputStore) SnapshotFiles() map[string]string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.files) == 0 {
		return nil
	}
	out := make(map[string]string, len(s.files))
	for k, v := range s.files {
		out[k] = v
	}
	return out
}

// RestoreFiles merges persisted output IDs back into the OutputStore on /resume.
func (s *OutputStore) RestoreFiles(files map[string]string) {
	if s == nil || len(files) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files == nil {
		s.files = map[string]string{}
	}
	for k, v := range files {
		if _, err := os.Stat(v); err == nil {
			s.files[k] = v
			if len(s.files) > s.seq {
				s.seq = len(s.files)
			}
		}
	}
}

var (
	inlineSpillIDRe = regexp.MustCompile(`完整输出已落盘\s*id=(?:"(out-[A-Za-z0-9_-]+)"|(out-[A-Za-z0-9_-]+))`)
	inlineReadIDRe  = regexp.MustCompile(`read_tool_output\(\s*id=(?:"(out-[A-Za-z0-9_-]+)"|(out-[A-Za-z0-9_-]+))`)
)

// trailingGovernanceFooter returns the trailing governance marker region of
// text: the final bracketed [提示：...] footnote, or a standalone
// read_tool_output(id=...) expression. Marker-shaped literals embedded in
// arbitrary tool output are not governance markers and must not be treated as
// retrievable output ids.
func trailingGovernanceFooter(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", false
	}
	if strings.HasSuffix(trimmed, "]") {
		candidate := trimmed
		if idx := strings.LastIndexByte(trimmed, '['); idx >= 0 {
			candidate = trimmed[idx:]
		} else if !strings.Contains(trimmed, "完整输出已落盘") {
			return "", false
		}
		if utf8.RuneCountInString(candidate) > 512 {
			return "", false
		}
		if strings.Contains(candidate, "提示：") || strings.Contains(candidate, "提示:") ||
			strings.Contains(candidate, "完整输出已落盘") {
			return candidate, true
		}
		return "", false
	}
	if !strings.ContainsAny(trimmed, "\r\n") && utf8.RuneCountInString(trimmed) <= 256 &&
		strings.HasPrefix(trimmed, "read_tool_output(") && strings.HasSuffix(trimmed, ")") {
		return trimmed, true
	}
	return "", false
}

// governanceMarker returns the bounded region that may contain a governance
// id: a trailing footer, the header line of an observation-masking summary
// (optionally followed by its generated critical-frame block), or a standalone
// read_tool_output expression.
func governanceMarker(text string) (string, bool) {
	if footer, ok := trailingGovernanceFooter(text); ok {
		return footer, true
	}
	trimmed := strings.TrimSpace(text)
	firstLine, rest, _ := strings.Cut(trimmed, "\n")
	if strings.HasPrefix(firstLine, "[obs-masked]") || strings.HasPrefix(firstLine, "[obs-masked-critical]") {
		rest = strings.TrimSpace(rest)
		if (rest == "" || strings.HasPrefix(rest, "--- critical frames")) && strings.Contains(firstLine, "read_tool_output(") {
			return firstLine, true
		}
	}
	return "", false
}

func inlineMarkerID(re *regexp.Regexp, region string) string {
	m := re.FindStringSubmatch(region)
	if len(m) != 3 {
		return ""
	}
	if m[1] != "" {
		return m[1]
	}
	return m[2]
}

func parseInlineMarkerID(region string) string {
	spillID := inlineMarkerID(inlineSpillIDRe, region)
	readID := inlineMarkerID(inlineReadIDRe, region)
	switch {
	case spillID != "" && readID != "":
		if spillID == readID {
			return spillID
		}
		return ""
	case spillID != "":
		return spillID
	default:
		return readID
	}
}

// InlineOutputID returns the OutputStore id referenced by a governance marker
// (trailing footer, obs-masked summary header, or standalone read_tool_output
// expression), ignoring incidental marker-shaped literals in output bodies.
func InlineOutputID(text string) string {
	region, ok := governanceMarker(text)
	if !ok {
		return ""
	}
	return parseInlineMarkerID(region)
}

// EnsureSaved returns the id referenced by a trailing governance footer when
// that id exists in this store, or stores text and returns the newly assigned
// id. It returns "" for a nil store or a failed write.
func (s *OutputStore) EnsureSaved(toolName, text string) string {
	if s == nil {
		return ""
	}
	if footer, ok := trailingGovernanceFooter(text); ok {
		if id := parseInlineMarkerID(footer); id != "" {
			s.mu.Lock()
			path := s.files[id]
			s.mu.Unlock()
			if path != "" {
				if _, err := os.Stat(path); err == nil {
					return id
				}
			}
		}
	}
	id, _, err := s.Save(toolName, text)
	if err != nil {
		return ""
	}
	return id
}

func (s *OutputStore) Save(toolName, fullText string) (string, int, error) {
	if s == nil {
		return "", len(fullText), fmt.Errorf("未启用工具输出存储")
	}
	sanitized, _ := security.RedactSecrets(fullText)
	sum := sha256.Sum256([]byte(sanitized))
	hashKey := hex.EncodeToString(sum[:])

	s.mu.Lock()
	if s.hashes == nil {
		s.hashes = map[string]string{}
	}
	if existing := s.hashes[hashKey]; existing != "" {
		path := s.files[existing]
		s.mu.Unlock()
		if path != "" {
			if _, err := os.Stat(path); err == nil {
				return existing, len(sanitized), nil
			}
		}
		s.mu.Lock()
	}
	s.seq++
	id := fmt.Sprintf("out-%d", s.seq)
	dir := s.dir
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "forge-tool-outputs")
	}
	s.mu.Unlock()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", len(sanitized), err
	}
	safeName := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, toolName)
	dst := filepath.Join(dir, fmt.Sprintf("%s-%s.log", id, safeName))
	if err := os.WriteFile(dst, []byte(sanitized), 0o600); err != nil {
		return "", len(sanitized), err
	}
	s.mu.Lock()
	s.files[id] = dst
	s.hashes[hashKey] = id
	s.mu.Unlock()
	return id, len(sanitized), nil
}

// FormatOffloaded returns fullText unchanged if <= maxInlineBytes, otherwise saves
// the full text to disk and returns a head+tail preview plus read_tool_output handle.
// The head keeps compile errors near the top and the tail keeps test summaries
// and failure lines at the end.
func (s *OutputStore) FormatOffloaded(toolName, fullText string, maxInlineBytes int) string {
	if maxInlineBytes <= 0 {
		maxInlineBytes = 16000
	}
	if len(fullText) <= maxInlineBytes {
		return fullText
	}
	if s == nil {
		if trunc, ok := textutil.TruncateBytes(fullText, maxInlineBytes); ok {
			return trunc + "\n…(输出已截断)"
		}
		return fullText
	}
	id, totalBytes, err := s.Save(toolName, fullText)
	if err != nil {
		if trunc, ok := textutil.TruncateBytes(fullText, maxInlineBytes); ok {
			return trunc + "\n…(输出已截断)"
		}
		return fullText
	}
	headBudget := (maxInlineBytes * 60) / 100
	tailBudget := maxInlineBytes - headBudget
	head, headTrunc := textutil.TruncateBytes(fullText, headBudget)
	if headTrunc {
		head = trimPartialLastLine(head, headBudget/2)
	}
	tail := tailPreview(fullText, tailBudget)
	totalLines := strings.Count(fullText, "\n") + 1
	return fmt.Sprintf("%s\n\n… [已省略中间部分；共 %d 行 / %d 字节；已保留头部与尾部，完整输出已落盘 id=%s] …\n\n%s\n\n[提示：调用 read_tool_output(id=%q, offset=1, limit=200) 或传入 grep 正则查阅完整日志]",
		strings.TrimRight(head, "\n"), totalLines, totalBytes, id, strings.TrimLeft(tail, "\n"), id)
}

// trimPartialLastLine drops the trailing partial line left by a byte cut when
// doing so keeps at least minKeep bytes, so the head preview ends on a line
// boundary whenever possible.
func trimPartialLastLine(s string, minKeep int) string {
	idx := strings.LastIndexByte(s, '\n')
	if idx < 0 || idx < minKeep {
		return s
	}
	return s[:idx]
}

// GovernToolOutput enforces the session-wide budget on a tool result before it
// reaches the model: each line is capped at maxLineChars runes, and any text
// that crosses either budget is written to the OutputStore in exchange for a
// head+tail preview plus a read_tool_output handle. Truncation never loses the
// full text: the stored copy is always the original result.
func (s *OutputStore) GovernToolOutput(toolName, text string, maxChars, maxLineChars int) string {
	capped, linesTruncated := capLineLengths(text, maxLineChars)
	if maxChars <= 0 {
		maxChars = toolOutputMaxChars
	}
	overBudget := utf8.RuneCountInString(capped) > maxChars
	if !linesTruncated && !overBudget {
		return text
	}
	// Preview the original, not the capped copy, so the head/tail budgets stay
	// meaningful; only the preview itself gets long-line markers.
	head, _ := textutil.TruncateBytes(text, toolOutputHeadBytes)
	head, _ = capLineLengths(head, maxLineChars)
	tail := ""
	if len(text) > toolOutputHeadBytes {
		tail, _ = capLineLengths(tailPreview(text, toolOutputTailBytes), maxLineChars)
	}
	totalLines := strings.Count(text, "\n") + 1
	totalRunes := utf8.RuneCountInString(text)
	totalBytes := len(text)
	reason := "输出过长"
	if linesTruncated && !overBudget {
		reason = "存在超长单行"
	}
	summary := fmt.Sprintf("… [%s：共 %d 行 / %d 字符 / %d 字节] …", reason, totalLines, totalRunes, totalBytes)
	preview := head + "\n\n" + summary
	if tail != "" {
		preview += "\n\n" + tail
	}
	id := ""
	if s != nil {
		if savedID, _, err := s.Save(toolName, text); err == nil {
			id = savedID
		}
	}
	if id == "" {
		return preview + "\n\n[提示：完整输出未能落盘，请缩小查询范围或改用 offset/head_limit 分页]"
	}
	return preview + fmt.Sprintf("\n\n[提示：完整输出已落盘 id=%q，可调用 read_tool_output(id=%q, offset=1, limit=200) 或传入 grep 正则查阅]",
		id, id)
}

// capLineLengths truncates every line longer than maxRunes code points and
// reports whether anything changed.
func capLineLengths(text string, maxRunes int) (string, bool) {
	if maxRunes <= 0 || text == "" {
		return text, false
	}
	var b strings.Builder
	written := 0
	changed := false
	lineStart := 0
	for i := 0; i <= len(text); i++ {
		if i < len(text) && text[i] != '\n' {
			continue
		}
		line := text[lineStart:i]
		if n := utf8.RuneCountInString(line); n > maxRunes {
			if !changed {
				changed = true
				b.Grow(len(text) + 64)
			}
			b.WriteString(text[written:lineStart])
			head, _ := textutil.TruncateRunes(line, maxRunes)
			b.WriteString(head)
			fmt.Fprintf(&b, " …[单行超长，已省略 %d 字符]", n-maxRunes)
			written = i
		}
		lineStart = i + 1
	}
	if !changed {
		return text, false
	}
	b.WriteString(text[written:])
	return b.String(), true
}

// tailPreview returns the last maxBytes of text starting on a rune and line
// boundary so the preview is readable.
func tailPreview(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	tail := text[len(text)-maxBytes:]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	if nl := strings.IndexByte(tail, '\n'); nl >= 0 && nl < len(tail)-1 {
		tail = tail[nl+1:]
	}
	return tail
}

func (s *OutputStore) Read(id string, offsetLine, limitLines int, grepPattern string) (string, error) {
	if s == nil {
		return "", fmt.Errorf("未启用工具输出存储")
	}
	s.mu.Lock()
	p := s.files[strings.TrimSpace(id)]
	s.mu.Unlock()
	if p == "" {
		return "", fmt.Errorf("未找到输出记录：%s", id)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	if strings.TrimSpace(grepPattern) != "" {
		re, err := regexp.Compile("(?i)" + grepPattern)
		if err != nil {
			return "", fmt.Errorf("无效正则：%w", err)
		}
		if limitLines <= 0 {
			limitLines = 120
		}
		var hits []string
		for i, l := range lines {
			if re.MatchString(l) {
				hits = append(hits, fmt.Sprintf("%4d | %s", i+1, l))
				if len(hits) >= limitLines {
					hits = append(hits, fmt.Sprintf("… 达到上限 %d 条匹配", limitLines))
					break
				}
			}
		}
		if len(hits) == 0 {
			return fmt.Sprintf("[%s] 未匹配到 %q（共 %d 行）", id, grepPattern, len(lines)), nil
		}
		return fmt.Sprintf("[%s | grep %q]\n%s", id, grepPattern, strings.Join(hits, "\n")), nil
	}
	if offsetLine < 1 {
		offsetLine = 1
	}
	if limitLines <= 0 {
		limitLines = 200
	} else if limitLines > 1000 {
		limitLines = 1000
	}
	start := offsetLine - 1
	if start > len(lines) {
		start = len(lines)
	}
	end := start + limitLines
	if end > len(lines) {
		end = len(lines)
	}
	var out []string
	for i := start; i < end; i++ {
		out = append(out, fmt.Sprintf("%4d | %s", i+1, lines[i]))
	}
	more := ""
	if end < len(lines) {
		more = fmt.Sprintf("\n… 共 %d 行，可用 offset=%d 继续读取", len(lines), end+1)
	}
	return fmt.Sprintf("[%s | 行 %d-%d / %d]\n%s%s", id, start+1, end, len(lines), strings.Join(out, "\n"), more), nil
}

func newReadToolOutputTool(store *OutputStore) *simpleTool {
	return &simpleTool{
		name:     "read_tool_output",
		desc:     "Page through or regex-search an offloaded oversized tool output log.",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"id":{"type":"string","description":"落盘输出 ID，例如 out-1"},
				"offset":{"type":"integer","description":"1-based 起始行号（默认 1）"},
				"limit":{"type":"integer","description":"最多返回行数（默认 200）"},
				"grep":{"type":"string","description":"可选：只返回匹配该正则的行"}
			},
			"required":["id"]
		}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			id, _ := strArg(args, "id")
			if strings.TrimSpace(id) == "" {
				return synth.NewToolErrorResult("缺少 id 参数"), nil
			}
			grepPat, _ := strArg(args, "grep")
			out, err := store.Read(id, intArg(args, "offset", 1), intArg(args, "limit", 200), grepPat)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}
