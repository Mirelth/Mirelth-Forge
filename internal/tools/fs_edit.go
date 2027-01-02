package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type fuzzyHit struct {
	start int
	end   int
	line  int
}

func normalizeLine(line string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(line)), " ")
}

func lineStarts(s string) []int {
	starts := []int{0}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func findAllExact(content, needle string) []int {
	var hits []int
	idx := 0
	for {
		pos := strings.Index(content[idx:], needle)
		if pos < 0 {
			break
		}
		abs := idx + pos
		hits = append(hits, abs)
		step := len(needle)
		if step < 1 {
			step = 1
		}
		idx = abs + step
	}
	return hits
}

func findAllFuzzy(content, needle string) []fuzzyHit {
	rawNeedle := strings.Split(needle, "\n")
	var needleLines []string
	for i, l := range rawNeedle {
		norm := normalizeLine(l)
		if norm == "" && i == len(rawNeedle)-1 {
			continue
		}
		needleLines = append(needleLines, norm)
	}
	if len(needleLines) == 0 {
		return nil
	}
	contentLines := strings.Split(content, "\n")
	normContent := make([]string, len(contentLines))
	for i, l := range contentLines {
		normContent[i] = normalizeLine(l)
	}
	starts := lineStarts(content)
	var hits []fuzzyHit
	for i := 0; i+len(needleLines) <= len(normContent); i++ {
		matched := true
		for j := 0; j < len(needleLines); j++ {
			if normContent[i+j] != needleLines[j] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		startOff := starts[i]
		endLine := i + len(needleLines) - 1
		endOff := len(content)
		if endLine+1 < len(starts) {
			endOff = starts[endLine+1] - 1
		}
		hits = append(hits, fuzzyHit{start: startOff, end: endOff, line: i + 1})
		i += len(needleLines) - 1
	}
	return hits
}

func computeEditResult(original, oldStr, newStr string, replaceAll bool) (updated string, note string, errMsg string) {
	if oldStr == "" {
		return "", "", "old_str 不能为空"
	}
	exact := findAllExact(original, oldStr)
	if len(exact) == 1 || (len(exact) > 1 && replaceAll) {
		if replaceAll {
			return strings.ReplaceAll(original, oldStr, newStr), fmt.Sprintf("替换 %d 处", len(exact)), ""
		}
		return original[:exact[0]] + newStr + original[exact[0]+len(oldStr):], "替换 1 处", ""
	}
	crlfCount := strings.Count(original, "\r\n")
	pureCrlf := crlfCount > 0 && crlfCount == strings.Count(original, "\n")
	if len(exact) == 0 && pureCrlf && !strings.Contains(oldStr, "\r\n") {
		lfOrig := strings.ReplaceAll(original, "\r\n", "\n")
		lfExact := findAllExact(lfOrig, oldStr)
		if len(lfExact) == 1 || (len(lfExact) > 1 && replaceAll) {
			var lfUpd string
			if replaceAll {
				lfUpd = strings.ReplaceAll(lfOrig, oldStr, newStr)
			} else {
				lfUpd = lfOrig[:lfExact[0]] + newStr + lfOrig[lfExact[0]+len(oldStr):]
			}
			return strings.ReplaceAll(lfUpd, "\n", "\r\n"), fmt.Sprintf("替换 %d 处，保留 CRLF", len(lfExact)), ""
		}
		if len(lfExact) > 1 {
			return "", "", fmt.Sprintf("old_str 在文件里出现 %d 次，请写得更具体或设置 replace_all=true", len(lfExact))
		}
	}
	if len(exact) > 1 {
		return "", "", fmt.Sprintf("old_str 在文件里出现 %d 次，请写得更具体或设置 replace_all=true", len(exact))
	}
	fuzzy := findAllFuzzy(original, oldStr)
	if len(fuzzy) == 0 {
		return "", "", "未找到 old_str（精确与模糊匹配均未命中）" + diagnoseEditMiss(original, oldStr)
	}
	if len(fuzzy) > 1 && !replaceAll {
		var locs []string
		for i := 0; i < len(fuzzy) && i < 5; i++ {
			locs = append(locs, fmt.Sprintf("第 %d 行", fuzzy[i].line))
		}
		return "", "", fmt.Sprintf("old_str 在模糊匹配下出现 %d 次（%s），请写得更具体或设置 replace_all=true", len(fuzzy), strings.Join(locs, ", "))
	}
	upd := original
	for i := len(fuzzy) - 1; i >= 0; i-- {
		h := fuzzy[i]
		upd = upd[:h.start] + newStr + upd[h.end:]
	}
	if pureCrlf && !strings.Contains(newStr, "\r\n") {
		upd = strings.ReplaceAll(strings.ReplaceAll(upd, "\r\n", "\n"), "\n", "\r\n")
	}
	if len(fuzzy) > 1 {
		return upd, fmt.Sprintf("模糊匹配替换 %d 处（已忽略空白/缩进差异）", len(fuzzy)), ""
	}
	return upd, fmt.Sprintf("模糊匹配第 %d 行（已忽略空白/缩进差异）", fuzzy[0].line), ""
}

// compactWhitespace removes every whitespace rune so near-matches that differ
// only in indentation, spacing, tabs or blank lines can be located.
func compactWhitespace(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// diagnoseEditMiss explains why old_str missed on a read-only basis. It never
// changes matching behavior or file content; it points at the closest code
// block by line range and reports indentation/whitespace differences so the
// model can read_file and retry instead of falling back to bash overwrites.
func diagnoseEditMiss(original, oldStr string) string {
	origNorm := strings.ReplaceAll(original, "\r\n", "\n")
	oldNorm := strings.ReplaceAll(oldStr, "\r\n", "\n")
	origLines := strings.Split(origNorm, "\n")
	oldLines := strings.Split(oldNorm, "\n")

	var needle []editBlockLine
	for i, l := range oldLines {
		if c := compactWhitespace(l); c != "" {
			needle = append(needle, editBlockLine{line: i + 1, text: c, raw: l})
		}
	}
	if len(needle) == 0 {
		return fmt.Sprintf("；提示：old_str 只包含空白字符。请调用 read_file 查看目标内容并复制原文（文件共 %d 行）。", len(origLines))
	}
	var content []editBlockLine
	for i, l := range origLines {
		if c := compactWhitespace(l); c != "" {
			content = append(content, editBlockLine{line: i + 1, text: c, raw: l})
		}
	}

	// Same non-empty lines ignoring all whitespace and blank lines: usually an
	// extra/missing blank line, trailing whitespace or indentation-only diff.
	for i := 0; i+len(needle) <= len(content); i++ {
		matched := true
		for j := range needle {
			if content[i+j].text != needle[j].text {
				matched = false
				break
			}
		}
		if matched {
			startLine := content[i].line
			endLine := content[i+len(needle)-1].line
			indentHints := collectIndentDiffs(needle, content[i:i+len(needle)])
			if startLine == endLine {
				msg := fmt.Sprintf("；提示：文件第 %d 行在忽略缩进/空白后与 old_str 完全一致，可能是行内空格/Tab 或缩进与原文不同。", startLine)
				if indentHints != "" {
					msg += "缩进差异：" + indentHints + "。"
				}
				return msg + fmt.Sprintf("请先 read_file 查看第 %d 行，复制原样文本（含缩进与行内空白）后重试。", startLine)
			}
			msg := fmt.Sprintf("；提示：文件第 %d-%d 行在忽略缩进/空白/空行后与 old_str 一致，可能多了或少了空行，或每行缩进/制表符与空格不同。", startLine, endLine)
			if indentHints != "" {
				msg += "缩进差异：" + indentHints + "。"
			}
			return msg + fmt.Sprintf("请先 read_file 查看第 %d 行附近，复制原样文本（含缩进、空行与行内空白）后重试。", startLine)
		}
	}

	// No line contains the same compacted text: find the closest contiguous
	// code block by bigram similarity and report its exact line range plus
	// indentation differences for the lines that drifted.
	closestHint := func() (string, bool) {
		best, score, ok := closestCodeBlock(needle, content)
		if !ok {
			return "", false
		}
		startLine := content[best].line
		endLine := content[best+len(needle)-1].line
		rangeLabel := fmt.Sprintf("文件第 %d 行", startLine)
		if startLine != endLine {
			rangeLabel = fmt.Sprintf("文件第 %d-%d 行", startLine, endLine)
		}
		aligned := content[best : best+len(needle)]
		var contentDiffs []string
		for j := range needle {
			if needle[j].text == aligned[j].text {
				continue
			}
			detail := fmt.Sprintf("old_str 第 %d 行与文件第 %d 行内容不完全一致", needle[j].line, aligned[j].line)
			if hint := describeIndentDiff(aligned[j].raw, needle[j].raw); hint != "" {
				detail += "（" + hint + "）"
			}
			contentDiffs = append(contentDiffs, detail)
		}
		indentHints := collectIndentDiffs(needle, aligned)
		percent := int(score*100 + 0.5)
		msg := fmt.Sprintf("；提示：最接近 old_str 的代码块位于%s（相似度约 %d%%）", rangeLabel, percent)
		if len(contentDiffs) > 0 {
			if len(contentDiffs) > 3 {
				contentDiffs = append(contentDiffs[:3], fmt.Sprintf("等共 %d 行不一致", len(contentDiffs)))
			}
			msg += "，差异：" + strings.Join(contentDiffs, "；")
		}
		if indentHints != "" {
			msg += "。缩进差异：" + indentHints
		}
		msg += fmt.Sprintf("。请先 read_file 查看第 %d 行附近，按文件原文（含缩进、空白与行内空格）修正 old_str 后重试。", startLine)
		return msg, true
	}

	// Multi-line blocks prefer the closest-block report (exact line range plus
	// per-line/indent differences); single-line misses keep the targeted partial
	// substring hint below, which is more specific for one-line old_str.
	if len(needle) > 1 {
		if hint, ok := closestHint(); ok {
			return hint
		}
	}

	// Longest non-empty needle line appearing inside a file line: the model
	// likely supplied a partial line or its block boundaries drifted.
	longest := needle[0]
	for _, n := range needle[1:] {
		if len(n.text) > len(longest.text) {
			longest = n
		}
	}
	for i, l := range origLines {
		c := compactWhitespace(l)
		if c == "" || !strings.Contains(c, longest.text) {
			continue
		}
		snippet := longest.text
		if trunc, ok := textutil.TruncateRunes(snippet, 40); ok {
			snippet = trunc + "…"
		}
		indentHint := describeIndentDiff(l, longest.raw)
		indentSuffix := ""
		if indentHint != "" {
			indentSuffix = "缩进差异：" + indentHint + "。"
		}
		if len(needle) == 1 {
			return fmt.Sprintf("；提示：文件第 %d 行在忽略空白后包含相同片段「%s」，但整行并不完全一致。%s请用 read_file(hashlines=true) 查看第 %d 行，用 start_anchor/end_anchor 锚点编辑或复制完整行作为 old_str。", i+1, snippet, indentSuffix, i+1)
		}
		return fmt.Sprintf("；提示：old_str 中的「%s」在忽略空白后出现在文件第 %d 行，但整段未能按行对齐。%s请用 read_file(hashlines=true) 查看第 %d 行附近，改用 start_anchor/end_anchor 或复制原样多行文本重试。", snippet, i+1, indentSuffix, i+1)
	}

	if hint, ok := closestHint(); ok {
		return hint
	}

	return fmt.Sprintf("；提示：文件共 %d 行，未发现近似片段。请调用 read_file(hashlines=true) 查看目标位置并使用 start_anchor/end_anchor（或 multi_edit）精确替换，也可复制原样 old_str 重试。", len(origLines))
}

type editBlockLine struct {
	line int
	text string
	raw  string
}

// lineBigrams holds the normalized text and rune-bigram counts of one line so
// closestCodeBlock can reuse them across every aligned pair instead of
// allocating maps inside the sliding window.
type lineBigrams struct {
	text  string
	grams map[string]int
	total int
}

func newLineBigrams(raw string) lineBigrams {
	normalized := normalizeLine(raw)
	lb := lineBigrams{text: normalized}
	if normalized == "" {
		return lb
	}
	runes := []rune(normalized)
	if len(runes) == 1 {
		lb.grams = map[string]int{string(runes): 1}
		lb.total = 1
		return lb
	}
	lb.grams = make(map[string]int, len(runes)-1)
	for i := 0; i+1 < len(runes); i++ {
		lb.grams[string(runes[i:i+2])]++
	}
	lb.total = len(runes) - 1
	return lb
}

func bigramDice(a, b lineBigrams) float64 {
	if a.text == b.text {
		return 1
	}
	if a.text == "" || b.text == "" {
		return 0
	}
	if len(a.grams) > len(b.grams) {
		a, b = b, a
	}
	shared := 0
	for g, ca := range a.grams {
		if cb := b.grams[g]; cb > 0 {
			if cb < ca {
				shared += cb
			} else {
				shared += ca
			}
		}
	}
	if a.total+b.total == 0 {
		return 0
	}
	return 2 * float64(shared) / float64(a.total+b.total)
}

// closestCodeBlock slides a window the size of needle over content and returns
// the best-aligned block when its mean line similarity clears the threshold.
// Per-line bigrams are computed once up front so large-file misses spend no
// per-pair allocation in the window loop.
func closestCodeBlock(needle, content []editBlockLine) (int, float64, bool) {
	const threshold = 0.45
	if len(needle) == 0 || len(content) < len(needle) {
		return 0, 0, false
	}
	needleGrams := make([]lineBigrams, len(needle))
	for j := range needle {
		needleGrams[j] = newLineBigrams(needle[j].raw)
	}
	contentGrams := make([]lineBigrams, len(content))
	for i := range content {
		contentGrams[i] = newLineBigrams(content[i].raw)
	}
	bestIdx := -1
	bestScore := 0.0
	for i := 0; i+len(needle) <= len(content); i++ {
		score := 0.0
		for j := range needleGrams {
			score += bigramDice(needleGrams[j], contentGrams[i+j])
		}
		score /= float64(len(needle))
		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx < 0 || bestScore < threshold {
		return 0, 0, false
	}
	return bestIdx, bestScore, true
}

func leadingIndent(line string) string {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return line[:i]
}

func indentDescription(ws string) string {
	if ws == "" {
		return "无缩进"
	}
	spaces := strings.Count(ws, " ")
	tabs := strings.Count(ws, "\t")
	switch {
	case tabs == 0:
		return fmt.Sprintf("%d 个空格", spaces)
	case spaces == 0:
		return fmt.Sprintf("%d 个 Tab", tabs)
	default:
		return fmt.Sprintf("%d 个空格 + %d 个 Tab", spaces, tabs)
	}
}

// describeIndentDiff explains how the leading whitespace of a file line differs
// from the old_str line, calling out Tab-vs-space mismatches explicitly.
func describeIndentDiff(fileLine, oldLine string) string {
	fw, ow := leadingIndent(fileLine), leadingIndent(oldLine)
	if fw == ow {
		return ""
	}
	msg := fmt.Sprintf("文件行首缩进为%s，old_str 为%s", indentDescription(fw), indentDescription(ow))
	ft, ot := strings.Contains(fw, "\t"), strings.Contains(ow, "\t")
	if ft != ot {
		if ft {
			msg += "（文件使用 Tab 缩进，old_str 使用空格）"
		} else {
			msg += "（文件使用空格缩进，old_str 使用 Tab）"
		}
	}
	return msg
}

// collectIndentDiffs summarizes indentation differences across an aligned
// block, listing the first few differing line pairs and the Tab/space style.
func collectIndentDiffs(needle, aligned []editBlockLine) string {
	var parts []string
	fileTabs, oldTabs := false, false
	for j := range needle {
		if j >= len(aligned) {
			break
		}
		fw, ow := leadingIndent(aligned[j].raw), leadingIndent(needle[j].raw)
		if strings.Contains(fw, "\t") {
			fileTabs = true
		}
		if strings.Contains(ow, "\t") {
			oldTabs = true
		}
		if fw == ow {
			continue
		}
		if len(parts) < 3 {
			parts = append(parts, fmt.Sprintf("old_str 第 %d 行与文件第 %d 行：%s", needle[j].line, aligned[j].line, describeIndentDiff(aligned[j].raw, needle[j].raw)))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	summary := strings.Join(parts, "；")
	if fileTabs != oldTabs {
		if fileTabs {
			summary += "（文件使用 Tab 缩进，old_str 使用空格）"
		} else {
			summary += "（文件使用空格缩进，old_str 使用 Tab）"
		}
	}
	return summary
}

func newEditFileTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "edit_file",
		desc:     "替换文件中一段文本（带歧义检查的模糊匹配），或用 start_anchor/end_anchor（来自 read_file hashlines=true）替换已校验的行区间，保留原编码、BOM 与换行。何时用：修改已读取的单个文件的少量局部内容。何时不用：多文件或用例式补丁用 apply_patch；同文件多处原子修改用 multi_edit；新建/整体覆盖用 write_file。反例：不要用于未读取的文件（会被先读后写守卫拒绝），也不要传 file_path/replaceAll 这类拼错参数名。",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","minLength":1},"old_str":{"type":"string"},"new_str":{"type":"string"},"replace_all":{"type":"boolean"},"start_anchor":{"type":"string","pattern":"^[0-9]+#[0-9a-fA-F]{3}$","description":"起始行锚点，例如 42#a3f（配合 read_file hashlines=true）"},"end_anchor":{"type":"string","pattern":"^[0-9]+#[0-9a-fA-F]{3}$","description":"结束行锚点（含）；省略则仅替换 start_anchor 单行"}},"required":["path","new_str"],"additionalProperties":false}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if target == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			oldStr, hasOld := strArg(args, "old_str")
			startAnchor, _ := strArg(args, "start_anchor")
			endAnchor, _ := strArg(args, "end_anchor")
			newStr, hasNew := strArg(args, "new_str")
			if !hasNew {
				return synth.NewToolErrorResult("缺少 new_str 参数，未改动任何文件。"), nil
			}
			if strings.TrimSpace(startAnchor) == "" && !hasOld {
				return synth.NewToolErrorResult("缺少 old_str 或 start_anchor 参数，未改动任何文件。"), nil
			}
			abs, err := security.ResolveWithin(cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if guard != nil && guard.Files != nil {
				if !guard.Files.Known(abs) {
					return synth.NewToolErrorResult("尚未读取文件 " + target + "，请先调用 read_file 查看内容后再修改（未改动任何文件）。"), nil
				}
				if serr := guard.Files.CheckNotStale(abs); serr != nil {
					return synth.NewToolErrorResult(serr.Error()), nil
				}
			}
			raw, err := os.ReadFile(abs)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			format := textutil.DetectTextFormat(raw)
			if format.Encoding == "latin1" {
				// Unknown legacy bytes: keep the raw byte view so untouched
				// content is preserved exactly.
				format.Encoding = ""
			}
			original := format.Decode(raw)
			if format.Encoding == "" {
				original = string(raw)
			}
			var upd, note, errMsg string
			if strings.TrimSpace(startAnchor) != "" {
				upd, note, errMsg = computeAnchorEditResult(original, startAnchor, endAnchor, newStr)
			} else {
				upd, note, errMsg = computeEditResult(original, oldStr, newStr, boolArg(args, "replace_all"))
			}
			if errMsg != "" {
				return synth.NewToolErrorResult(errMsg), nil
			}
			if format.CRLF {
				upd = textutil.NormalizeNewlines(upd, true)
			} else if !strings.Contains(original, "\r") {
				upd = textutil.NormalizeNewlines(upd, false)
			}
			out := []byte(upd)
			encNote := ""
			if format.Encoding != "" {
				encoded, encErr := format.Encode(upd)
				if encErr != nil {
					return synth.NewToolErrorResult(encErr.Error()), nil
				}
				out = encoded
				if format.Encoding != "utf-8" {
					encNote = "，" + format.Encoding + " 编码已保留"
				}
			}
			if err := writeFilePreserveModeAtomic(abs, out, 0o644); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if guard != nil && guard.Files != nil {
				guard.Files.Record(abs, out)
			}
			return synth.NewToolResult(fmt.Sprintf("已修改 %s（%s%s）", security.RelativeDisplay(cwd, abs), note, encNote)), nil
		},
	}
}

type multiEditItem struct {
	OldStr      string
	NewStr      string
	ReplaceAll  bool
	StartAnchor string
	EndAnchor   string
}

// computeMultiEditResult applies edits sequentially in memory (or against
// original line hashes when all items use start_anchor) so the entire batch
// succeeds or fails atomically without writing partial changes.
func computeMultiEditResult(original string, edits []multiEditItem) (string, []string, string) {
	if len(edits) == 0 {
		return "", nil, "edits 不能为空，未改动任何文件。"
	}
	anchorCount := 0
	for _, item := range edits {
		if strings.TrimSpace(item.StartAnchor) != "" {
			anchorCount++
		}
	}
	if anchorCount == len(edits) {
		return computeAnchorMultiEditResult(original, edits)
	}
	if anchorCount > 0 {
		return "", nil, "multi_edit 不允许混用 old_str 与 start_anchor（请统一使用其中一种模式），未改动任何文件。"
	}
	cur := original
	notes := make([]string, 0, len(edits))
	for i, item := range edits {
		upd, note, errMsg := computeEditResult(cur, item.OldStr, item.NewStr, item.ReplaceAll)
		if errMsg != "" {
			return "", nil, fmt.Sprintf("第 %d 处修改失败：%s（未改动任何文件）", i+1, errMsg)
		}
		cur = upd
		notes = append(notes, note)
	}
	return cur, notes, ""
}

func parseMultiEditItems(raw any) ([]multiEditItem, string) {
	arr, ok := raw.([]any)
	if !ok || len(arr) == 0 {
		return nil, "edits 必须是非空数组，未改动任何文件。"
	}
	items := make([]multiEditItem, 0, len(arr))
	for i, entry := range arr {
		m, ok := entry.(map[string]any)
		if !ok {
			return nil, fmt.Sprintf("第 %d 处修改必须是对象 {old_str|start_anchor,end_anchor?,new_str,replace_all?}", i+1)
		}
		oldStr, hasOld := strArg(m, "old_str")
		startAnchor, _ := strArg(m, "start_anchor")
		endAnchor, _ := strArg(m, "end_anchor")
		newStr, hasNew := strArg(m, "new_str")
		if strings.TrimSpace(startAnchor) == "" && !hasOld {
			return nil, fmt.Sprintf("第 %d 处修改缺少 old_str 或 start_anchor 参数，未改动任何文件。", i+1)
		}
		if !hasNew {
			return nil, fmt.Sprintf("第 %d 处修改缺少 new_str 参数，未改动任何文件。", i+1)
		}
		items = append(items, multiEditItem{
			OldStr:      oldStr,
			NewStr:      newStr,
			ReplaceAll:  boolArg(m, "replace_all"),
			StartAnchor: startAnchor,
			EndAnchor:   endAnchor,
		})
	}
	return items, ""
}

func newMultiEditTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "multi_edit",
		desc:     "原子地对单个文件依次应用多处替换（或基于一次 read_file hashlines=true 快照的 start_anchor/end_anchor 行替换），全部成功或全部回滚，并保留原编码、BOM 与换行。何时用：同一文件需要多处局部修改且要求原子性。何时不用：跨多个文件用 apply_patch；只改一处用 edit_file；整文件重写用 write_file。反例：不要在多处修改失败时依赖部分写入（本工具不会部分提交），也不要传 root 或 top-level replace_all 等拼错参数。",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"path":{"type":"string"},
				"edits":{
					"type":"array",
					"items":{
						"type":"object",
						"properties":{
							"old_str":{"type":"string"},
							"new_str":{"type":"string"},
							"replace_all":{"type":"boolean"},
							"start_anchor":{"type":"string","pattern":"^[0-9]+#[0-9a-fA-F]{3}$"},
							"end_anchor":{"type":"string","pattern":"^[0-9]+#[0-9a-fA-F]{3}$"}
						},
						"required":["new_str"],
						"additionalProperties":false
					}
				}
			},
			"required":["path","edits"],
			"additionalProperties":false
		}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if target == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			edits, parseErr := parseMultiEditItems(args["edits"])
			if parseErr != "" {
				return synth.NewToolErrorResult(parseErr), nil
			}
			abs, err := security.ResolveWithin(cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if guard != nil && guard.Files != nil {
				if !guard.Files.Known(abs) {
					return synth.NewToolErrorResult("尚未读取文件 " + target + "，请先调用 read_file 查看内容后再修改（未改动任何文件）。"), nil
				}
				if serr := guard.Files.CheckNotStale(abs); serr != nil {
					return synth.NewToolErrorResult(serr.Error()), nil
				}
			}
			raw, err := os.ReadFile(abs)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			format := textutil.DetectTextFormat(raw)
			if format.Encoding == "latin1" {
				format.Encoding = ""
			}
			original := format.Decode(raw)
			if format.Encoding == "" {
				original = string(raw)
			}
			upd, notes, errMsg := computeMultiEditResult(original, edits)
			if errMsg != "" {
				return synth.NewToolErrorResult(errMsg), nil
			}
			if format.CRLF {
				upd = textutil.NormalizeNewlines(upd, true)
			} else if !strings.Contains(original, "\r") {
				upd = textutil.NormalizeNewlines(upd, false)
			}
			out := []byte(upd)
			encNote := ""
			if format.Encoding != "" {
				encoded, encErr := format.Encode(upd)
				if encErr != nil {
					return synth.NewToolErrorResult(encErr.Error()), nil
				}
				out = encoded
				if format.Encoding != "utf-8" {
					encNote = "，" + format.Encoding + " 编码已保留"
				}
			}
			if err := writeFilePreserveModeAtomic(abs, out, 0o644); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if guard != nil && guard.Files != nil {
				guard.Files.Record(abs, out)
			}
			return synth.NewToolResult(fmt.Sprintf("已原子修改 %s（共 %d 处：%s%s）", security.RelativeDisplay(cwd, abs), len(edits), strings.Join(notes, "；"), encNote)), nil
		},
	}
}

type patchHunk struct {
	oldLines []string
	newLines []string
	oldStart int
}

type filePatch struct {
	path  string
	kind  string // update | add | delete
	hunks []patchHunk
	lines []string
}

func parseUnifiedDiff(patch string) []filePatch {
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	var files []filePatch
	var cur *filePatch
	var hunk *patchHunk
	oldRem, newRem := 0, 0
	flushHunk := func() {
		if cur != nil && hunk != nil {
			cur.hunks = append(cur.hunks, *hunk)
		}
		hunk = nil
	}
	flushFile := func() {
		flushHunk()
		if cur != nil {
			files = append(files, *cur)
		}
		cur = nil
	}
	hunkRe := regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "*** Update File:"):
			flushFile()
			p := strings.TrimSpace(strings.TrimPrefix(line, "*** Update File:"))
			cur = &filePatch{path: p, kind: "update"}
		case strings.HasPrefix(line, "*** Add File:"):
			flushFile()
			p := strings.TrimSpace(strings.TrimPrefix(line, "*** Add File:"))
			cur = &filePatch{path: p, kind: "add"}
		case strings.HasPrefix(line, "*** Delete File:"):
			flushFile()
			p := strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File:"))
			cur = &filePatch{path: p, kind: "delete"}
		case strings.HasPrefix(line, "*** Begin Patch") || strings.HasPrefix(line, "*** End Patch"):
			continue
		case strings.HasPrefix(line, "--- ") && (hunk == nil || (oldRem <= 0 && newRem <= 0)):
			flushFile()
			p := strings.TrimSpace(strings.TrimPrefix(line, "--- "))
			p = strings.TrimPrefix(strings.TrimPrefix(p, "a/"), "b/")
			cur = &filePatch{path: p, kind: "update"}
		case strings.HasPrefix(line, "+++ ") && (hunk == nil || (oldRem <= 0 && newRem <= 0)):
			if cur != nil {
				p := strings.TrimSpace(strings.TrimPrefix(line, "+++ "))
				p = strings.TrimPrefix(strings.TrimPrefix(p, "a/"), "b/")
				cur.path = p
			}
		default:
			if m := hunkRe.FindStringSubmatch(line); m != nil {
				flushHunk()
				start, _ := strconv.Atoi(m[1])
				oldRem = 1
				if m[2] != "" {
					oldRem, _ = strconv.Atoi(m[2])
				}
				newRem = 1
				if m[4] != "" {
					newRem, _ = strconv.Atoi(m[4])
				}
				hunk = &patchHunk{oldStart: start}
				continue
			}
			if cur == nil {
				continue
			}
			if cur.kind == "add" {
				if strings.HasPrefix(line, "+") || strings.HasPrefix(line, " ") {
					cur.lines = append(cur.lines, line[1:])
				}
				continue
			}
			if hunk == nil {
				continue
			}
			if oldRem <= 0 && newRem <= 0 && strings.TrimSpace(line) == "" {
				continue
			}
			if strings.HasPrefix(line, `\`) {
				continue
			}
			if line == "" {
				hunk.oldLines = append(hunk.oldLines, "")
				hunk.newLines = append(hunk.newLines, "")
				continue
			}
			switch line[0] {
			case ' ':
				hunk.oldLines = append(hunk.oldLines, line[1:])
				hunk.newLines = append(hunk.newLines, line[1:])
				oldRem--
				newRem--
			case '-':
				hunk.oldLines = append(hunk.oldLines, line[1:])
				oldRem--
			case '+':
				hunk.newLines = append(hunk.newLines, line[1:])
				newRem--
			}
		}
	}
	flushFile()
	var out []filePatch
	for _, f := range files {
		if f.kind != "update" || len(f.hunks) > 0 {
			out = append(out, f)
		}
	}
	return out
}

func applyHunks(content string, hunks []patchHunk) (string, error) {
	crlfCount := strings.Count(content, "\r\n")
	pureCrlf := crlfCount > 0 && crlfCount == strings.Count(content, "\n")
	norm := content
	if pureCrlf {
		norm = strings.ReplaceAll(content, "\r\n", "\n")
	}
	fileLines := strings.Split(norm, "\n")
	matchAt := func(idx int, block []string, fuzzy bool) bool {
		if idx+len(block) > len(fileLines) {
			return false
		}
		for j, b := range block {
			if fuzzy {
				if normalizeLine(fileLines[idx+j]) != normalizeLine(b) {
					return false
				}
			} else if fileLines[idx+j] != b {
				return false
			}
		}
		return true
	}
	for hi, h := range hunks {
		hint := h.oldStart - 1
		if hint < 0 {
			hint = 0
		}
		found := -1
		if len(h.oldLines) == 0 {
			found = min(hint, len(fileLines))
		} else {
			start := max(0, hint-3)
			for _, from := range []int{start, 0} {
				for i := from; i+len(h.oldLines) <= len(fileLines); i++ {
					if matchAt(i, h.oldLines, false) {
						found = i
						break
					}
				}
				if found >= 0 {
					break
				}
			}
			if found < 0 {
				var fuzzyHits []int
				for i := 0; i+len(h.oldLines) <= len(fileLines); i++ {
					if matchAt(i, h.oldLines, true) {
						fuzzyHits = append(fuzzyHits, i)
					}
				}
				if len(fuzzyHits) == 1 {
					found = fuzzyHits[0]
				} else if len(fuzzyHits) > 1 {
					return "", fmt.Errorf("第 %d 个 hunk 在模糊匹配下命中 %d 处，存在歧义，请提供更多上下文行", hi+1, len(fuzzyHits))
				}
			}
		}
		if found < 0 {
			return "", fmt.Errorf("第 %d 个 hunk 找不到落点（期望第 %d 行附近）", hi+1, h.oldStart)
		}
		updated := make([]string, 0, len(fileLines)-len(h.oldLines)+len(h.newLines))
		updated = append(updated, fileLines[:found]...)
		updated = append(updated, h.newLines...)
		updated = append(updated, fileLines[found+len(h.oldLines):]...)
		fileLines = updated
	}
	out := strings.Join(fileLines, "\n")
	if pureCrlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out, nil
}

func newApplyPatchTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "apply_patch",
		desc:     "Atomically apply a unified diff across multiple hunks/files; aborts entirely if any hunk fails or target files changed externally.",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"patch":{"type":"string"}},"required":["patch"]}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			patchText, _ := strArg(args, "patch")
			if strings.TrimSpace(patchText) == "" {
				return synth.NewToolErrorResult("缺少 patch 参数"), nil
			}
			files := parseUnifiedDiff(patchText)
			if len(files) == 0 {
				return synth.NewToolErrorResult("未从 patch 解析出任何改动"), nil
			}
			type staged struct {
				abs     string
				rel     string
				del     bool
				content []byte
			}
			var plan []staged
			for _, f := range files {
				abs, err := security.ResolveWithin(cwd, f.path)
				if err != nil {
					return synth.NewToolErrorResult(err.Error()), nil
				}
				rel := security.RelativeDisplay(cwd, abs)
				if guard != nil && guard.Files != nil {
					switch f.kind {
					case "update", "delete":
						if !guard.Files.Known(abs) {
							return synth.NewToolErrorResult(fmt.Sprintf("%s：尚未读取文件，请先调用 read_file 查看内容后再修改（未写入任何文件）", rel)), nil
						}
					case "add":
						if _, statErr := os.Stat(abs); statErr == nil && !guard.Files.Known(abs) {
							return synth.NewToolErrorResult(fmt.Sprintf("%s：目标文件已存在但尚未读取，请先 read_file（未写入任何文件）", rel)), nil
						}
					}
					if f.kind == "update" || f.kind == "delete" {
						if serr := guard.Files.CheckNotStale(abs); serr != nil {
							return synth.NewToolErrorResult(fmt.Sprintf("%s：%v（未写入任何文件）", rel, serr)), nil
						}
					}
				}
				switch f.kind {
				case "delete":
					plan = append(plan, staged{abs: abs, rel: rel, del: true})
				case "add":
					plan = append(plan, staged{abs: abs, rel: rel, content: []byte(strings.Join(f.lines, "\n"))})
				default:
					raw, err := os.ReadFile(abs)
					if err != nil {
						return synth.NewToolErrorResult("文件不存在，未写入：" + rel), nil
					}
					format := textutil.DetectTextFormat(raw)
					if format.Encoding == "latin1" {
						format.Encoding = ""
					}
					original := format.Decode(raw)
					if format.Encoding == "" {
						original = string(raw)
					}
					upd, err := applyHunks(original, f.hunks)
					if err != nil {
						return synth.NewToolErrorResult(fmt.Sprintf("%s: %v（未写入任何文件）", rel, err)), nil
					}
					if format.CRLF {
						upd = textutil.NormalizeNewlines(upd, true)
					} else if !strings.Contains(original, "\r") {
						upd = textutil.NormalizeNewlines(upd, false)
					}
					out := []byte(upd)
					if format.Encoding != "" {
						encoded, encErr := format.Encode(upd)
						if encErr != nil {
							return synth.NewToolErrorResult(fmt.Sprintf("%s: %v（未写入任何文件）", rel, encErr)), nil
						}
						out = encoded
					}
					plan = append(plan, staged{abs: abs, rel: rel, content: out})
				}
			}
			type backup struct {
				abs     string
				existed bool
				data    []byte
			}
			var backups []backup
			seen := map[string]bool{}
			rollback := func() {
				for i := len(backups) - 1; i >= 0; i-- {
					b := backups[i]
					if !b.existed {
						_ = os.Remove(b.abs)
					} else {
						_ = os.MkdirAll(filepath.Dir(b.abs), 0o755)
						_ = writeFilePreserveModeAtomic(b.abs, b.data, 0o644)
					}
				}
			}
			var summary []string
			for _, item := range plan {
				if !seen[item.abs] {
					seen[item.abs] = true
					data, err := os.ReadFile(item.abs)
					backups = append(backups, backup{abs: item.abs, existed: err == nil, data: data})
				}
				if item.del {
					if err := os.Remove(item.abs); err != nil && !os.IsNotExist(err) {
						rollback()
						return synth.NewToolErrorResult("写入中途失败，已回滚：" + err.Error()), nil
					}
					summary = append(summary, "删除 "+item.rel)
					continue
				}
				if err := os.MkdirAll(filepath.Dir(item.abs), 0o755); err != nil {
					rollback()
					return synth.NewToolErrorResult("写入中途失败，已回滚：" + err.Error()), nil
				}
				if err := writeFilePreserveModeAtomic(item.abs, item.content, 0o644); err != nil {
					rollback()
					return synth.NewToolErrorResult("写入中途失败，已回滚：" + err.Error()), nil
				}
				summary = append(summary, "写入 "+item.rel)
			}
			if guard != nil && guard.Files != nil {
				for _, item := range plan {
					if item.del {
						guard.Files.Forget(item.abs)
						continue
					}
					guard.Files.Record(item.abs, item.content)
				}
			}
			return synth.NewToolResult(strings.Join(summary, "\n")), nil
		},
	}
}
