package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

// hashlineEnvEnabled reports whether FORGE_HASHLINE opts read_file into
// hash-anchored line rendering by default.
func hashlineEnvEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_HASHLINE"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// lineHash returns the 3-character lowercase hex content hash for a single line
// (trailing CR/LF excluded so CRLF and LF views produce identical anchors).
func lineHash(line string) string {
	norm := strings.TrimRight(line, "\r\n")
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])[:3]
}

// formatLineWithHash renders a 1-based line number with an optional #xxx content
// hash prefix. Leaving useHash false keeps the historic "%4d | %s" format.
func formatLineWithHash(lineNo int, line string, useHash bool) string {
	if useHash {
		return fmt.Sprintf("%4d#%s | %s", lineNo, lineHash(line), line)
	}
	return fmt.Sprintf("%4d | %s", lineNo, line)
}

type lineAnchor struct {
	Line int
	Hash string
}

// parseLineAnchor parses anchors such as "42#a3f", "L42#a3f", or "42".
func parseLineAnchor(raw string) (lineAnchor, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return lineAnchor{}, fmt.Errorf("锚点不能为空")
	}
	if strings.HasPrefix(s, "L") || strings.HasPrefix(s, "l") {
		s = s[1:]
	}
	linePart, hashPart := s, ""
	if idx := strings.IndexByte(s, '#'); idx >= 0 {
		linePart = strings.TrimSpace(s[:idx])
		hashPart = strings.ToLower(strings.TrimSpace(s[idx+1:]))
	}
	lineNo, err := strconv.Atoi(linePart)
	if err != nil || lineNo < 1 {
		return lineAnchor{}, fmt.Errorf("无效行锚点 %q（格式应为 行号#3位哈希，例如 42#a3f 或 42）", raw)
	}
	if hashPart != "" && len(hashPart) < 3 {
		return lineAnchor{}, fmt.Errorf("锚点 %q 的哈希长度不足（至少 3 位十六进制）", raw)
	}
	if len(hashPart) > 3 {
		hashPart = hashPart[:3]
	}
	return lineAnchor{Line: lineNo, Hash: hashPart}, nil
}

func splitLinesPreserveTrailing(original string) (lines []string, hasTrailingNL bool) {
	norm := strings.ReplaceAll(original, "\r\n", "\n")
	hasTrailingNL = strings.HasSuffix(norm, "\n")
	if hasTrailingNL {
		norm = strings.TrimSuffix(norm, "\n")
	}
	if norm == "" && !hasTrailingNL {
		return []string{}, false
	}
	return strings.Split(norm, "\n"), hasTrailingNL
}

func joinLinesPreserveTrailing(lines []string, hasTrailingNL bool) string {
	out := strings.Join(lines, "\n")
	if hasTrailingNL && len(lines) > 0 {
		out += "\n"
	}
	return out
}

func validateAnchorRange(lines []string, startRaw, endRaw string) (lineAnchor, lineAnchor, string) {
	start, err := parseLineAnchor(startRaw)
	if err != nil {
		return lineAnchor{}, lineAnchor{}, err.Error()
	}
	if start.Hash == "" {
		return lineAnchor{}, lineAnchor{}, "start_anchor 必须包含 #3位内容哈希（裸行号可绕过哈希校验）；请先 read_file(hashlines=true) 获取 行号#哈希 锚点"
	}
	end := start
	if strings.TrimSpace(endRaw) != "" {
		end, err = parseLineAnchor(endRaw)
		if err != nil {
			return lineAnchor{}, lineAnchor{}, err.Error()
		}
		if end.Hash == "" {
			return lineAnchor{}, lineAnchor{}, "end_anchor 必须包含 #3位内容哈希（裸行号可绕过哈希校验）；请先 read_file(hashlines=true) 获取 行号#哈希 锚点"
		}
	}
	if len(lines) == 0 {
		return lineAnchor{}, lineAnchor{}, "文件为空，行锚点超出范围"
	}
	if start.Line > len(lines) {
		return lineAnchor{}, lineAnchor{}, fmt.Sprintf("start_anchor 第 %d 行超出文件总行数（共 %d 行）", start.Line, len(lines))
	}
	if end.Line > len(lines) {
		return lineAnchor{}, lineAnchor{}, fmt.Sprintf("end_anchor 第 %d 行超出文件总行数（共 %d 行）", end.Line, len(lines))
	}
	if end.Line < start.Line {
		return lineAnchor{}, lineAnchor{}, fmt.Sprintf("end_anchor（第 %d 行）不能小于 start_anchor（第 %d 行）", end.Line, start.Line)
	}
	check := func(label string, a lineAnchor) string {
		if a.Hash == "" {
			return ""
		}
		actual := lineHash(lines[a.Line-1])
		if actual != a.Hash {
			preview := strings.TrimSpace(strings.TrimRight(lines[a.Line-1], "\r\n"))
			if trunc, cut := textutil.TruncateRunes(preview, 80); cut {
				preview = trunc + "…"
			}
			return fmt.Sprintf("%s 哈希不匹配：第 %d 行期望 #%s，实际 #%s（内容：%q）。请先 read_file(hashlines=true) 核对最新锚点",
				label, a.Line, a.Hash, actual, preview)
		}
		return ""
	}
	if msg := check("start_anchor", start); msg != "" {
		return lineAnchor{}, lineAnchor{}, msg
	}
	if end.Line != start.Line || end.Hash != "" {
		if msg := check("end_anchor", end); msg != "" {
			return lineAnchor{}, lineAnchor{}, msg
		}
	}
	return start, end, ""
}

func replacementLines(newStr string) []string {
	if newStr == "" {
		return nil
	}
	norm := strings.ReplaceAll(newStr, "\r\n", "\n")
	return strings.Split(norm, "\n")
}

// computeAnchorEditResult replaces the inclusive 1-based line range
// [startRaw, endRaw] (verified against optional #xxx hashes) with newStr.
func computeAnchorEditResult(original, startRaw, endRaw, newStr string) (updated, note, errMsg string) {
	lines, hasTrailingNL := splitLinesPreserveTrailing(original)
	start, end, errMsg := validateAnchorRange(lines, startRaw, endRaw)
	if errMsg != "" {
		return "", "", errMsg
	}
	repl := replacementLines(newStr)
	out := make([]string, 0, len(lines)-(end.Line-start.Line+1)+len(repl))
	out = append(out, lines[:start.Line-1]...)
	out = append(out, repl...)
	out = append(out, lines[end.Line:]...)
	if start.Line == end.Line {
		note = fmt.Sprintf("锚点替换第 %d 行（#%s）", start.Line, lineHash(lines[start.Line-1]))
	} else {
		note = fmt.Sprintf("锚点替换第 %d-%d 行", start.Line, end.Line)
	}
	return joinLinesPreserveTrailing(out, hasTrailingNL), note, ""
}

type validatedAnchorEdit struct {
	origIdx int
	start   lineAnchor
	end     lineAnchor
	newStr  string
}

// computeAnchorMultiEditResult validates every anchor edit against the
// original file lines first, rejects overlapping ranges, and applies edits in
// descending line order so callers can reference one read_file snapshot.
func computeAnchorMultiEditResult(original string, edits []multiEditItem) (string, []string, string) {
	if len(edits) == 0 {
		return "", nil, "edits 不能为空，未改动任何文件。"
	}
	lines, hasTrailingNL := splitLinesPreserveTrailing(original)
	plan := make([]validatedAnchorEdit, 0, len(edits))
	for i, item := range edits {
		start, end, errMsg := validateAnchorRange(lines, item.StartAnchor, item.EndAnchor)
		if errMsg != "" {
			return "", nil, fmt.Sprintf("第 %d 处修改失败：%s（未改动任何文件）", i+1, errMsg)
		}
		plan = append(plan, validatedAnchorEdit{
			origIdx: i,
			start:   start,
			end:     end,
			newStr:  item.NewStr,
		})
	}
	sort.Slice(plan, func(i, j int) bool {
		if plan[i].start.Line != plan[j].start.Line {
			return plan[i].start.Line < plan[j].start.Line
		}
		return plan[i].origIdx < plan[j].origIdx
	})
	for i := 1; i < len(plan); i++ {
		if plan[i].start.Line <= plan[i-1].end.Line {
			return "", nil, fmt.Sprintf("锚点区间重叠：第 %d 处（第 %d-%d 行）与第 %d 处（第 %d-%d 行），未改动任何文件。",
				plan[i-1].origIdx+1, plan[i-1].start.Line, plan[i-1].end.Line,
				plan[i].origIdx+1, plan[i].start.Line, plan[i].end.Line)
		}
	}
	notes := make([]string, len(edits))
	out := append([]string(nil), lines...)
	for i := len(plan) - 1; i >= 0; i-- {
		p := plan[i]
		repl := replacementLines(p.newStr)
		next := make([]string, 0, len(out)-(p.end.Line-p.start.Line+1)+len(repl))
		next = append(next, out[:p.start.Line-1]...)
		next = append(next, repl...)
		next = append(next, out[p.end.Line:]...)
		out = next
		if p.start.Line == p.end.Line {
			notes[p.origIdx] = fmt.Sprintf("锚点替换第 %d 行", p.start.Line)
		} else {
			notes[p.origIdx] = fmt.Sprintf("锚点替换第 %d-%d 行", p.start.Line, p.end.Line)
		}
	}
	return joinLinesPreserveTrailing(out, hasTrailingNL), notes, ""
}
