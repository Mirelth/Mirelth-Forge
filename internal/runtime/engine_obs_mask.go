package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const (
	obsKeepRecentDefault    = 5
	obsMaskBatchDefault     = 8
	obsFoldThresholdDefault = 1500
	obsRecentEditWindow     = 16
	obsSummaryErrorRunes    = 160

	obsMaskTag = "[obs-masked]"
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
		if s.preserveCriticalFrame(m.Content, prog) {
			continue
		}
		toolName := prog.toolNameByCallID[m.ToolCallID]
		if toolName == "" {
			toolName = "tool"
		}
		cacheKey := m.ToolCallID + "|" + shortGuardHash(m.Content)
		summary, ok := s.obsMaskCache[cacheKey]
		if !ok {
			id := s.obsOutputs.EnsureSaved(toolName, m.Content)
			summary = buildObsMaskedSummary(toolName, m.Content, m.IsToolError, id)
			s.obsMaskCache[cacheKey] = summary
		}
		if out == nil {
			out = make([]synth.ChatMessage, len(messages))
			copy(out, messages)
		}
		out[i].Content = summary
	}
	if out == nil {
		return messages
	}
	return out
}

// preserveCriticalFrame keeps historical compile/test errors that
// reference a file the agent edited recently, so the exact error frame is
// not lost while folding older observations.
func (s *promptGuardState) preserveCriticalFrame(content string, prog guardProgress) bool {
	if len(prog.modifiedFiles) == 0 {
		return false
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || !isCriticalErrorLine(line) {
			continue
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
	}
	return false
}

var (
	obsExitStatusRe  = regexp.MustCompile(`(?i)(?:exit\s+status|exit\s+code|exited\s+with(?:\s+(?:status|code))?|return\s*code|returncode)\s*[=:]?\s*(-?\d+)`)
	obsBracketExitRe = regexp.MustCompile(`(?i)\[exit(?:\s*code)?\s*[=:]?\s*(-?\d+)\]`)
	obsExitWordRe    = regexp.MustCompile(`(?i)(?:exit\s+status|exit\s+code|returncode)\s*[=:]?\s*([a-z_]+)`)
)

func obsExtractExitCode(content string, isErr bool) string {
	if m := obsExitStatusRe.FindStringSubmatch(content); len(m) == 2 {
		return m[1]
	}
	if m := obsBracketExitRe.FindStringSubmatch(content); len(m) == 2 {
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
	if id == "" {
		b.WriteString(" output_id=none")
	} else {
		fmt.Fprintf(&b, " output_id=%s (use read_tool_output id=%q for full log)", id, id)
	}
	return b.String()
}
