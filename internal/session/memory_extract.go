package session

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MemoryCandidate is a durable fact extracted from a completed turn before it
// is merged into the SQLite memory index.
type MemoryCandidate struct {
	Content    string
	Scope      string // "project" | "global"
	Domain     string // preference | constraint | convention | decision | fact
	Tags       string
	Importance float64
	ExpiresAt  int64
	// Evidence is the verbatim user fragment that justifies the candidate. The
	// LLM extractor requires it for preferences; it is not persisted.
	Evidence string
	// Supersedes lists existing memory texts this candidate makes obsolete.
	Supersedes []string
}

// autoMemoryMaxCandidates bounds how many memories a single turn may add.
const autoMemoryMaxCandidates = 5

// secretishMemory reports whether a line looks like it carries a credential.
// Such lines are never auto-persisted, even when they use a memory trigger.
func secretishMemory(low string) bool {
	for _, bad := range []string{
		"password", "passwd", "api key", "apikey", "api_key", "secret",
		"access token", "private key", "密码", "密钥", "令牌", "口令",
	} {
		if strings.Contains(low, bad) {
			return true
		}
	}
	return false
}

type memoryTrigger struct {
	phrases    []string
	domain     string
	importance float64
	global     bool
}

var memoryTriggers = []memoryTrigger{
	{
		phrases:    []string{"记住", "请记住", "牢记", "remember that", "remember:", "keep in mind", "别忘了", "不要忘记"},
		domain:     "fact",
		importance: 1.5,
	},
	{
		phrases:    []string{"以后都", "以后请", "以后不要", "接下来都", "from now on", "always use", "never use", "always ", "never ", "默认使用", "统一使用"},
		domain:     "preference",
		importance: 1.3,
		global:     true,
	},
	{
		phrases:    []string{"我偏好", "我喜欢", "我习惯", "我更愿意", "i prefer", "i like", "my preference"},
		domain:     "preference",
		importance: 1.2,
		global:     true,
	},
	{
		phrases:    []string{"必须", "禁止", "不要使用", "不能使用", "must use", "must not", "do not use", "don't use"},
		domain:     "constraint",
		importance: 1.3,
	},
	{
		phrases:    []string{"规范", "约定", "convention", "standard:", "代码风格", "style guide"},
		domain:     "convention",
		importance: 1.2,
	},
	{
		phrases:    []string{"决定", "决策", "decision:", "adr:", "architecture decision"},
		domain:     "decision",
		importance: 1.4,
	},
	{
		phrases:    []string{"本项目", "这个项目", "该仓库", "this project", "this repo", "项目使用", "we use"},
		domain:     "fact",
		importance: 1.1,
	},
}

// splitMemorySentences breaks a user turn into candidate statements while
// preserving code lines and slash commands untouched for later filtering.
func splitMemorySentences(text string) []string {
	replacer := strings.NewReplacer("。", "\n", "；", "\n", ";", "\n", "！", "\n", "!", "\n")
	text = replacer.Replace(text)
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, line)
	}
	return out
}

func trimMemoryBullet(line string) string {
	line = strings.TrimSpace(line)
	for _, prefix := range []string{"- ", "* ", "+ ", "• "} {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(line, prefix))
		}
	}
	// Numbered list: "1. ", "2) "
	i := 0
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	if i > 0 && i+1 < len(line) && (line[i] == '.' || line[i] == ')') && line[i+1] == ' ' {
		return strings.TrimSpace(line[i+2:])
	}
	return line
}

// ExtractMemoryCandidates applies conservative heuristics to the user's turn:
// only statements with an explicit memory/preference/constraint trigger are
// retained, questions and credential-like lines are dropped, and project vs
// global scope is inferred from the wording.
func ExtractMemoryCandidates(userInput, _ string) []MemoryCandidate {
	if strings.TrimSpace(userInput) == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []MemoryCandidate
	for _, raw := range splitMemorySentences(userInput) {
		line := trimMemoryBullet(raw)
		if line == "" || strings.HasPrefix(line, "/") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "#") {
			continue
		}
		low := strings.ToLower(line)
		if secretishMemory(low) {
			continue
		}
		var matched *memoryTrigger
		for i := range memoryTriggers {
			t := &memoryTriggers[i]
			for _, p := range t.phrases {
				if strings.Contains(low, p) {
					matched = t
					break
				}
			}
			if matched != nil {
				break
			}
		}
		if matched == nil {
			continue
		}
		// Pure questions are usually requests, not durable facts.
		if strings.HasSuffix(line, "?") || strings.HasSuffix(line, "？") {
			continue
		}
		content := strings.TrimSpace(strings.TrimRight(line, ".。"))
		if n := len([]rune(content)); n < 8 || n > 400 {
			continue
		}
		norm := normalizeMemoryContent(content)
		if seen[norm] {
			continue
		}
		seen[norm] = true
		scope := "project"
		if matched.global || strings.Contains(low, "所有项目") || strings.Contains(low, "跨项目") || strings.Contains(low, "all projects") {
			scope = "global"
		}
		out = append(out, MemoryCandidate{
			Content:    content,
			Scope:      scope,
			Domain:     matched.domain,
			Tags:       "auto," + matched.domain,
			Importance: matched.importance,
			ExpiresAt:  memoryExpiry(low),
		})
		if len(out) >= autoMemoryMaxCandidates {
			break
		}
	}
	return out
}

// memoryExpiry turns relative phrases ("本周", "this week", "暂时") into a
// short TTL so transient preferences expire instead of polluting recall.
func memoryExpiry(low string) int64 {
	now := time.Now()
	switch {
	case strings.Contains(low, "今天") || strings.Contains(low, "today"):
		return now.Add(24 * time.Hour).UnixMilli()
	case strings.Contains(low, "本周") || strings.Contains(low, "this week"):
		return now.Add(7 * 24 * time.Hour).UnixMilli()
	case strings.Contains(low, "本月") || strings.Contains(low, "this month"):
		return now.Add(30 * 24 * time.Hour).UnixMilli()
	case strings.Contains(low, "暂时") || strings.Contains(low, "temporarily") || strings.Contains(low, "for now"):
		return now.Add(14 * 24 * time.Hour).UnixMilli()
	default:
		return 0
	}
}

// memoryTokens tokenizes mixed Latin/CJK text: Latin words are tokens and CJK
// runs contribute unigrams plus adjacent bigrams, which gives useful overlap
// for Chinese paraphrases without a segmenter.
func memoryTokens(s string) map[string]struct{} {
	s = strings.ToLower(s)
	out := map[string]struct{}{}
	var latin strings.Builder
	var prevCJK rune
	flush := func() {
		if latin.Len() >= 2 {
			out[latin.String()] = struct{}{}
		}
		latin.Reset()
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			latin.WriteRune(r)
			prevCJK = 0
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			flush()
			out[string(r)] = struct{}{}
			if prevCJK != 0 {
				out[string(prevCJK)+string(r)] = struct{}{}
			}
			prevCJK = r
		default:
			flush()
			prevCJK = 0
		}
	}
	flush()
	return out
}

// MemorySimilarity returns a 0..1 Jaccard overlap between two statements.
func MemorySimilarity(a, b string) float64 {
	ta, tb := memoryTokens(a), memoryTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	inter := 0
	for t := range ta {
		if _, ok := tb[t]; ok {
			inter++
		}
	}
	union := len(ta) + len(tb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// memoryHasNegation reports whether a statement carries negation/polarity that
// flips its meaning (e.g. "不要使用中文" vs "使用中文").
func memoryHasNegation(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return false
	}
	for _, phrase := range []string{
		"不要", "不能", "不得", "禁止", "勿", "别用", "别使用", "别写", "不要用",
		"不是", "无需", "不用", "不准", "不允许", "避免", "禁止使用",
		"never", "do not", "don't", "dont", "must not", "mustn't", "avoid",
		"forbidden", "prohibit", "no longer",
	} {
		if strings.Contains(low, phrase) {
			return true
		}
	}
	return false
}

// memoryPolarityCompatible returns false when one statement is negated and the
// other is affirmative, so opposite instructions are never merged.
func memoryPolarityCompatible(a, b string) bool {
	return memoryHasNegation(a) == memoryHasNegation(b)
}

// shouldMergeMemory decides whether an extracted candidate restates an
// existing memory rather than adding a new one.
func shouldMergeMemory(existing, candidate string) bool {
	ea, ca := normalizeMemoryContent(existing), normalizeMemoryContent(candidate)
	if ea == ca {
		return true
	}
	if !memoryPolarityCompatible(ea, ca) {
		return false
	}
	// Compare rune counts, not bytes: short Chinese phrases are multi-byte and
	// must not swallow longer opposite instructions via substring matching.
	if utf8.RuneCountInString(ea) >= 8 && utf8.RuneCountInString(ca) >= 8 &&
		(strings.Contains(ea, ca) || strings.Contains(ca, ea)) {
		return true
	}
	return MemorySimilarity(ea, ca) >= 0.65
}

// RememberAsync extracts durable memories from a completed turn and merges them
// into the SQLite index off the critical path. The returned channel closes when
// the background write finishes; callers may ignore it and tests can wait.
func RememberAsync(dataDir, cwd, userInput, assistantOutput string) <-chan struct{} {
	done := make(chan struct{})
	candidates := ExtractMemoryCandidates(userInput, assistantOutput)
	if len(candidates) == 0 || strings.TrimSpace(dataDir) == "" {
		close(done)
		return done
	}
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		idx, err := OpenMemoryIndex(dataDir)
		if err != nil {
			return
		}
		defer idx.Close()
		for _, c := range candidates {
			_, _, _ = idx.AddWithOptions(cwd, c)
		}
	}()
	return done
}
