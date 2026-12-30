package session

import (
	"strings"
	"testing"
	"time"
)

func TestExtractMemoryCandidatesHeuristics(t *testing.T) {
	input := strings.Join([]string{
		"- 记住：本项目使用 pnpm 作为包管理器",
		"- 以后都用 tabs 缩进",
		"我的密码是 hunter2",
		"你觉得这样好吗？",
		"随便聊聊今天天气",
	}, "\n")
	cands := ExtractMemoryCandidates(input, "")
	if len(cands) != 2 {
		t.Fatalf("candidates = %d (%+v), want 2", len(cands), cands)
	}
	if cands[0].Scope != "project" || cands[0].Domain != "fact" {
		t.Errorf("first candidate = %+v, want project/fact", cands[0])
	}
	if cands[1].Scope != "global" || cands[1].Domain != "preference" {
		t.Errorf("second candidate = %+v, want global/preference", cands[1])
	}
	for _, c := range cands {
		if strings.Contains(strings.ToLower(c.Content), "hunter2") {
			t.Fatal("credential-like line was extracted")
		}
		if !strings.Contains(c.Tags, "auto,") {
			t.Errorf("tags = %q, want auto prefix", c.Tags)
		}
	}
}

func TestExtractMemoryExpiry(t *testing.T) {
	cands := ExtractMemoryCandidates("以后请暂时使用 tabs 缩进", "")
	if len(cands) != 1 {
		t.Fatalf("candidates = %d, want 1", len(cands))
	}
	if cands[0].ExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("expected a future expiry, got %d", cands[0].ExpiresAt)
	}
}

func TestMemorySimilaritySymmetry(t *testing.T) {
	a := "本项目统一使用 pnpm 作为包管理器"
	b := "本项目使用 pnpm 作为包管理器"
	ab, ba := MemorySimilarity(a, b), MemorySimilarity(b, a)
	if ab != ba {
		t.Fatalf("similarity not symmetric: %f vs %f", ab, ba)
	}
	if ab < 0.65 {
		t.Fatalf("similarity = %f, want >= 0.65 for a paraphrase", ab)
	}
	if MemorySimilarity(a, "部署脚本位于 scripts/ 目录") >= 0.65 {
		t.Fatal("unrelated statements should not be considered similar")
	}
}

func TestAddWithOptionsMergesNearDuplicates(t *testing.T) {
	idx, err := OpenMemoryIndex(t.TempDir())
	if err != nil {
		t.Fatalf("OpenMemoryIndex: %v", err)
	}
	defer idx.Close()
	cwd := t.TempDir()

	first := MemoryCandidate{
		Content:    "本项目使用 pnpm 作为包管理器",
		Scope:      "project",
		Domain:     "convention",
		Tags:       "auto,convention",
		Importance: 1.2,
	}
	if _, merged, err := idx.AddWithOptions(cwd, first); err != nil || merged {
		t.Fatalf("first insert merged=%v err=%v", merged, err)
	}
	second := MemoryCandidate{
		Content:    "本项目统一使用 pnpm 作为包管理器",
		Scope:      "project",
		Domain:     "constraint",
		Tags:       "auto,constraint",
		Importance: 1.4,
	}
	rec, merged, err := idx.AddWithOptions(cwd, second)
	if err != nil {
		t.Fatalf("second insert: %v", err)
	}
	if !merged {
		t.Fatal("expected near-duplicate to merge")
	}
	if got := rec.Content; got != second.Content {
		t.Errorf("merged content = %q, want longer %q", got, second.Content)
	}
	if !strings.Contains(rec.Tags, "convention") || !strings.Contains(rec.Tags, "constraint") {
		t.Errorf("merged tags = %q, want union", rec.Tags)
	}
	if rec.Importance < 1.4 {
		t.Errorf("merged importance = %f, want >= 1.4", rec.Importance)
	}
	var count int
	if err := idx.db.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("rows = %d, want 1 after merge", count)
	}
}

func TestRememberAsyncPersists(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	done := RememberAsync(dataDir, cwd, "记住：本项目使用 pnpm 作为包管理器；以后都使用 tabs 缩进", "")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RememberAsync did not finish")
	}
	recs, err := SearchPersistentMemory(dataDir, cwd, "pnpm", 10)
	if err != nil {
		t.Fatalf("SearchPersistentMemory: %v", err)
	}
	if len(recs) == 0 {
		t.Fatal("expected the extracted project memory to be searchable")
	}
	all, err := SearchPersistentMemory(dataDir, cwd, "", 10)
	if err != nil {
		t.Fatalf("SearchPersistentMemory empty query: %v", err)
	}
	var global int
	for _, r := range all {
		if r.Scope == "global" && strings.Contains(r.Content, "tabs") {
			global++
		}
	}
	if global != 1 {
		t.Fatalf("global tabs memories = %d, want 1", global)
	}
}

func TestRememberAsyncNothingToExtract(t *testing.T) {
	done := RememberAsync(t.TempDir(), t.TempDir(), "今天天气怎么样？", "")
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("RememberAsync should close immediately when nothing matches")
	}
}

func TestH13ShouldMergeMemoryPolarityAndRuneLength(t *testing.T) {
	if shouldMergeMemory("使用中文", "日志不要使用中文，统一用英文") {
		t.Fatal("affirmative short Chinese phrase must not swallow negated instruction")
	}
	if shouldMergeMemory("日志不要使用中文，统一用英文", "使用中文") {
		t.Fatal("negated instruction must not merge with affirmative phrase")
	}
	if shouldMergeMemory("不要使用 tabs 缩进", "必须使用 tabs 缩进") {
		t.Fatal("opposite polarity instructions must not merge")
	}
	if !shouldMergeMemory("本项目统一使用 pnpm 作为包管理器", "本项目使用 pnpm 作为包管理器") {
		t.Fatal("positive near-duplicates should still merge")
	}
}
