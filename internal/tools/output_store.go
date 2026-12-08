package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// OutputStore persists oversized tool outputs under <dataDir>/tool-outputs/
// so agents never lose full build/test logs while keeping context windows compact.
type OutputStore struct {
	mu    sync.Mutex
	dir   string
	seq   int
	files map[string]string
}

func NewOutputStore(dataDir string) *OutputStore {
	dir := ""
	if dataDir != "" {
		dir = filepath.Join(dataDir, "tool-outputs")
	}
	return &OutputStore{
		dir:   dir,
		files: map[string]string{},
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

func (s *OutputStore) Save(toolName, fullText string) (string, int, error) {
	if s == nil {
		return "", len(fullText), fmt.Errorf("未启用工具输出存储")
	}
	s.mu.Lock()
	s.seq++
	id := fmt.Sprintf("out-%d", s.seq)
	dir := s.dir
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "forge-tool-outputs")
	}
	s.mu.Unlock()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", len(fullText), err
	}
	safeName := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, toolName)
	dst := filepath.Join(dir, fmt.Sprintf("%s-%s.log", id, safeName))
	sanitized, _ := security.RedactSecrets(fullText)
	if err := os.WriteFile(dst, []byte(sanitized), 0o600); err != nil {
		return "", len(sanitized), err
	}
	s.mu.Lock()
	s.files[id] = dst
	s.mu.Unlock()
	return id, len(sanitized), nil
}

// FormatOffloaded returns fullText unchanged if <= maxInlineBytes, otherwise saves
// the full text to disk and returns a head+tail preview plus read_tool_output handle.
func (s *OutputStore) FormatOffloaded(toolName, fullText string, maxInlineBytes int) string {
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
	head, _ := textutil.TruncateBytes(fullText, headBudget)
	tailRaw := fullText
	if len(tailRaw) > tailBudget {
		tailRaw = tailRaw[len(tailRaw)-tailBudget:]
		if nl := strings.IndexByte(tailRaw, '\n'); nl >= 0 && nl < len(tailRaw)-1 {
			tailRaw = tailRaw[nl+1:]
		}
	}
	totalLines := strings.Count(fullText, "\n") + 1
	return fmt.Sprintf("%s\n\n… [已省略中间部分；共 %d 行 / %d 字节，完整输出已落盘 id=%s] …\n\n%s\n\n[提示：调用 read_tool_output(id=%q, offset=1, limit=200) 或传入 grep 正则查阅完整日志]",
		strings.TrimRight(head, "\n"), totalLines, totalBytes, id, strings.TrimLeft(tailRaw, "\n"), id)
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
		desc:     "分页或按正则查阅已落盘的完整大工具输出日志（如超长 bash 测试/编译日志或 grep 结果）。",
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
