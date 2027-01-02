package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const (
	obsKeepRecentDefault    = 5
	obsMaskBatchDefault     = 8
	obsFoldThresholdDefault = 1500
	obsRecentEditWindow     = 16
	obsSummaryErrorRunes    = 160

	obsMaskTag = "[obs-masked]"

	obsMaskCriticalTag       = "[obs-masked-critical]"
	obsCriticalContextLines  = 2
	obsCriticalMaxLines      = 12
	obsCriticalMaxChars      = 1500
	obsCriticalLineRunes     = 180
	obsCriticalHeaderComment = "--- critical frames (matching lines +/-2 context; full log via read_tool_output) ---"
)

type obsMaskConfig struct {
	enabled       bool
	keepRecent    int
	batchRounds   int
	foldThreshold int
}

func obsMaskConfigFromEnv() obsMaskConfig {
	cfg := obsMaskConfig{
		enabled:       true,
		keepRecent:    obsKeepRecentDefault,
		batchRounds:   obsMaskBatchDefault,
		foldThreshold: obsFoldThresholdDefault,
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_OBS_MASK"))); v != "" {
		switch v {
		case "0", "false", "off", "no":
			cfg.enabled = false
		}
	}
	if v := strings.TrimSpace(os.Getenv("FORGE_OBS_KEEP_RECENT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			cfg.keepRecent = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("FORGE_OBS_MASK_BATCH")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.batchRounds = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("FORGE_OBS_FOLD_CHARS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.foldThreshold = n
		}
	}
	if cfg.batchRounds <= 0 {
		cfg.batchRounds = obsMaskBatchDefault
	}
	if cfg.foldThreshold <= 0 {
		cfg.foldThreshold = obsFoldThresholdDefault
	}
	return cfg
}

// advanceObsWatermark moves the masking boundary forward only on batch
// round multiples so the projected prefix stays byte-stable across most
// requests (prompt-cache friendly). The latest keepRecent tool rounds are
// always kept intact because the watermark never exceeds total-keepRecent.
func (s *promptGuardState) advanceObsWatermark(totalRounds int) int {
	if s.obsCfg.batchRounds <= 0 {
		s.obsCfg.batchRounds = obsMaskBatchDefault
	}
	if s.obsNextAdvance <= 0 {
		s.obsNextAdvance = s.obsCfg.batchRounds
	}
	if totalRounds >= s.obsNextAdvance {
		if eligible := totalRounds - s.obsCfg.keepRecent; eligible > s.obsMaskWatermark {
			s.obsMaskWatermark = eligible
		}
		s.obsNextAdvance = totalRounds + s.obsCfg.batchRounds
	}
	if maxW := totalRounds - s.obsCfg.keepRecent; s.obsMaskWatermark > maxW {
		s.obsMaskWatermark = maxW
	}
	if s.obsMaskWatermark < 0 {
		s.obsMaskWatermark = 0
	}
	return s.obsMaskWatermark
}

// projectObsMasked returns a non-destructive projection of messages where
// older tool outputs beyond the watermark and above the fold threshold are
// replaced by a single-line summary pointing at the full OutputStore copy.
func (s *promptGuardState) projectObsMasked(messages []synth.ChatMessage, prog guardProgress) []synth.ChatMessage {
	if !s.obsCfg.enabled {
		return messages
	}
	watermark := s.advanceObsWatermark(prog.totalToolRounds)
	if watermark <= 0 {
		return messages
	}
	if s.obsMaskCache == nil {
		s.obsMaskCache = map[string]string{}
	}
	var out []synth.ChatMessage
	maskedCount := 0
	for i, m := range messages {
		if strings.ToLower(strings.TrimSpace(m.Role)) != "tool" {
			continue
		}
		round := 0
		if i < len(prog.toolMsgRounds) {
			round = prog.toolMsgRounds[i]
		}
		if round <= 0 || round > watermark {
			continue
		}
		if utf8.RuneCountInString(m.Content) <= s.obsCfg.foldThreshold {
			continue
		}
		toolName := prog.toolNameByCallID[m.ToolCallID]
		if toolName == "" {
			toolName = "tool"
		}
		baseKey := m.ToolCallID + "|" + shortGuardHash(m.Content)
		id := s.obsMaskIDs[baseKey]
		if id == "" {
			id = s.obsOutputs.EnsureSaved(toolName, m.Content)
			if id == "" {
				// Without an OutputStore id there is no retrieval path for the
				// full output, so keep the original observation intact.
				continue
			}
			s.obsMaskIDs[baseKey] = id
		}
		// Critical-frame applicability depends on recently edited files and
		// their edit rounds (so incrementally folded summaries can upgrade to
		// critical excerpts after an edit, and stale excerpts expire).
		cacheKey := baseKey + "|" + obsCriticalCacheSignature(prog)
		replacement, ok := s.obsMaskCache[cacheKey]
		if !ok {
			if excerpt, matched := s.criticalFrameExcerpt(m.Content, prog); matched {
				replacement = buildObsMaskedCriticalExcerpt(toolName, m.Content, m.IsToolError, id, excerpt)
			} else {
				replacement = buildObsMaskedSummary(toolName, m.Content, m.IsToolError, id)
			}
			s.obsMaskCache[cacheKey] = replacement
		}
		if out == nil {
			out = make([]synth.ChatMessage, len(messages))
			copy(out, messages)
		}
		out[i].Content = replacement
		maskedCount++
	}
	s.obsMaskedLast = maskedCount
	if out == nil {
		return messages
	}
	return out
}

func obsCriticalCacheSignature(prog guardProgress) string {
	if len(prog.modifiedFiles) == 0 {
		return ""
	}
	parts := make([]string, 0, len(prog.modifiedFiles))
	for path, editRound := range prog.modifiedFiles {
		if prog.totalToolRounds-editRound > obsRecentEditWindow {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s@%d", path, editRound))
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

func criticalLineReferencesModifiedFile(line string, prog guardProgress) bool {
	if len(prog.modifiedFiles) == 0 {
		return false
	}
	lowerLine := strings.ToLower(filepath.ToSlash(line))
	for path, editRound := range prog.modifiedFiles {
		if prog.totalToolRounds-editRound > obsRecentEditWindow {
			continue
		}
		lowerPath := strings.ToLower(path)
		if lowerPath == "" {
			continue
		}
		if strings.Contains(lowerLine, lowerPath) {
			return true
		}
		base := strings.ToLower(filepath.Base(lowerPath))
		if len(base) >= 3 && strings.Contains(lowerLine, base) {
			return true
		}
	}
	return false
}

// criticalFrameExcerpt keeps matching critical lines that reference a
// recently edited file plus a bounded window of surrounding context, instead
// of retaining the entire historical tool output.
func (s *promptGuardState) criticalFrameExcerpt(content string, prog guardProgress) (string, bool) {
	if len(prog.modifiedFiles) == 0 {
		return "", false
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var matches []int
	matchSet := map[int]bool{}
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || !isCriticalErrorLine(line) {
			continue
		}
		if criticalLineReferencesModifiedFile(line, prog) {
			matches = append(matches, i)
			matchSet[i] = true
		}
	}
	if len(matches) == 0 {
		return "", false
	}
	selected := map[int]bool{}
	for _, idx := range matches {
		start := idx - obsCriticalContextLines
		if start < 0 {
			start = 0
		}
		end := idx + obsCriticalContextLines
		if end >= len(lines) {
			end = len(lines) - 1
		}
		for j := start; j <= end; j++ {
			if len(selected) >= obsCriticalMaxLines && !matchSet[j] {
				continue
			}
			selected[j] = true
		}
	}
	var b strings.Builder
	chars := 0
	last := -2
	for i := 0; i < len(lines); i++ {
		if !selected[i] {
			continue
		}
		if last >= 0 && i > last+1 && b.Len() > 0 {
			b.WriteString("  ...\n")
		}
		line := truncateGuardRunes(strings.TrimRight(lines[i], "\r"), obsCriticalLineRunes)
		entry := fmt.Sprintf("%4d | %s\n", i+1, line)
		if !matchSet[i] && chars+len(entry) > obsCriticalMaxChars {
			continue
		}
		b.WriteString(entry)
		chars += len(entry)
		last = i
	}
	return strings.TrimRight(b.String(), "\n"), true
}

func buildObsMaskedCriticalExcerpt(toolName, content string, isErr bool, id, excerpt string) string {
	header := strings.Replace(buildObsMaskedSummary(toolName, content, isErr, id), obsMaskTag, obsMaskCriticalTag, 1)
	if excerpt == "" {
		return header
	}
	return header + "\n" + obsCriticalHeaderComment + "\n" + excerpt
}

var (
	obsExitStatusRe  = regexp.MustCompile(`(?i)(?:exit\s+status|exit\s+code|exited\s+with(?:\s+(?:status|code))?|return\s*code|returncode)\s*[=:]?\s*(-?\d+)`)
	obsBracketExitRe = regexp.MustCompile(`(?i)\[exit(?:\s*code)?\s*[=:]?\s*(-?\d+)\]`)
	obsExitEqualsRe  = regexp.MustCompile(`(?i)\bexit\s*=\s*(-?\d+)`)
	obsExitWordRe    = regexp.MustCompile(`(?i)(?:exit\s+status|exit\s+code|returncode)\s*[=:]?\s*([a-z_]+)`)
)

func obsExtractExitCode(content string, isErr bool) string {
	if m := obsExitStatusRe.FindStringSubmatch(content); len(m) == 2 {
		return m[1]
	}
	if m := obsBracketExitRe.FindStringSubmatch(content); len(m) == 2 {
		return m[1]
	}
	if m := obsExitEqualsRe.FindStringSubmatch(content); len(m) == 2 {
		return m[1]
	}
	if m := obsExitWordRe.FindStringSubmatch(content); len(m) == 2 {
		return strings.ToLower(m[1])
	}
	if isErr {
		return "error"
	}
	return "n/a"
}

func isCriticalErrorLine(line string) bool {
	lower := strings.ToLower(line)
	for _, marker := range []string{
		"error", "panic:", "fatal:", "traceback", "exception", "fail",
		"undefined:", "cannot ", "could not ", "no such file", "not found",
		"syntax error", "compilation", "unresolved", "assertion",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func obsFirstErrorLine(content string) string {
	for _, raw := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || !isCriticalErrorLine(line) {
			continue
		}
		return truncateGuardRunes(line, obsSummaryErrorRunes)
	}
	return ""
}

func truncateGuardRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "…"
}

func buildObsMaskedSummary(toolName, content string, isErr bool, id string) string {
	toolName = normalizeGuardText(toolName)
	if toolName == "" {
		toolName = "tool"
	}
	chars := utf8.RuneCountInString(content)
	lines := strings.Count(content, "\n") + 1
	exit := obsExtractExitCode(content, isErr)
	errLine := obsFirstErrorLine(content)
	var b strings.Builder
	fmt.Fprintf(&b, "%s tool=%s chars=%d lines=%d exit=%s", obsMaskTag, toolName, chars, lines, exit)
	if errLine != "" {
		fmt.Fprintf(&b, " first_error=%q", errLine)
	}
	if id != "" {
		fmt.Fprintf(&b, " output_id=%s (use read_tool_output(id=%q) for full log)", id, id)
	}
	return b.String()
}
