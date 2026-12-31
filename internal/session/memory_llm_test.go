package session

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func stubCompleter(payload string) MemoryCompleter {
	return func(context.Context, string, string) (string, error) {
		return payload, nil
	}
}

func memoryJSON(items string) string {
	return `{"memories":[` + items + `]}`
}

func candidateByCategory(t *testing.T, cands []MemoryCandidate, domain string) MemoryCandidate {
	t.Helper()
	for _, c := range cands {
		if c.Domain == domain {
			return c
		}
	}
	t.Fatalf("no candidate with domain %q in %+v", domain, cands)
	return MemoryCandidate{}
}

func TestExtractMemoriesLLMFourCategories(t *testing.T) {
	input := strings.Join([]string{
		"以后都用 pnpm 作为包管理器",
		"本次会话约定：提交信息用中文",
		"项目决定把构建脚本放到 scripts/build.sh",
		"踩坑：Windows 上必须用 Git Bash 跑脚本",
	}, "\n")
	payload := memoryJSON(strings.Join([]string{
		`{"category":"user_preference","content":"用户偏好使用 pnpm 作为包管理器","scope":"global","evidence":"以后都用 pnpm 作为包管理器","importance":1.4}`,
		`{"category":"session_convention","content":"提交信息使用中文","scope":"project","importance":1.2}`,
		`{"category":"fact_decision","content":"构建脚本位于 scripts/build.sh","scope":"project","importance":1.5}`,
		`{"category":"practice_pitfall","content":"Windows 上需用 Git Bash 运行脚本","scope":"project","importance":1.3}`,
	}, ","))
	cands, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{UserInput: input})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands) != 4 {
		t.Fatalf("candidates = %d (%+v), want 4", len(cands), cands)
	}
	pref := candidateByCategory(t, cands, "preference")
	if pref.Scope != "global" {
		t.Errorf("preference scope = %q, want global", pref.Scope)
	}
	for _, domain := range []string{"convention", "decision", "constraint"} {
		if got := candidateByCategory(t, cands, domain).Scope; got != "project" {
			t.Errorf("%s scope = %q, want project", domain, got)
		}
	}
	for _, c := range cands {
		if !strings.Contains(c.Tags, "llm") {
			t.Errorf("tags = %q, want llm marker", c.Tags)
		}
	}
}

func TestExtractMemoriesLLMRequiresPreferenceEvidence(t *testing.T) {
	input := "以后都用 pnpm 作为包管理器"
	payload := memoryJSON(strings.Join([]string{
		`{"category":"user_preference","content":"用户偏好使用 pnpm","scope":"global","evidence":""}`,
		`{"category":"user_preference","content":"用户偏好 yarn","scope":"global","evidence":"我更喜欢 yarn"}`,
		`{"category":"fact_decision","content":"本项目使用 pnpm 作为包管理器","scope":"project"}`,
	}, ","))
	cands, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{UserInput: input})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("candidates = %d (%+v), want only the evidence-backed facts", len(cands), cands)
	}
	if cands[0].Domain != "decision" {
		t.Fatalf("kept domain = %q, want decision", cands[0].Domain)
	}
}

func TestExtractMemoriesLLMRedactsSecrets(t *testing.T) {
	input := "我的 API key 是 sk-abcdefghijklmnop1234，请记住"
	payload := memoryJSON(strings.Join([]string{
		`{"category":"fact_decision","content":"用户的 API key 是 sk-abcdefghijklmnop1234","scope":"global"}`,
		`{"category":"fact_decision","content":"token=ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ012345","scope":"global"}`,
		`{"category":"fact_decision","content":"配置密码是 hunter2secret","scope":"project"}`,
		`{"category":"practice_pitfall","content":"私钥 -----BEGIN OPENSSH PRIVATE KEY----- AAAAB3NzaC1yc2E","scope":"project"}`,
		`{"category":"fact_decision","content":"使用 eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijkl 访问","scope":"project"}`,
	}, ","))
	cands, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{UserInput: input})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	for _, c := range cands {
		if containsMemorySecret(c.Content) {
			t.Fatalf("secret survived redaction: %q", c.Content)
		}
		if strings.Contains(c.Content, "hunter2") || strings.Contains(c.Content, "ghp_") ||
			strings.Contains(c.Content, "BEGIN OPENSSH") || strings.Contains(c.Content, "eyJhbGci") {
			t.Fatalf("credential value stored: %q", c.Content)
		}
	}
	if len(cands) != 1 {
		t.Fatalf("candidates = %d (%+v), want the redacted statement only", len(cands), cands)
	}
	if !strings.Contains(cands[0].Content, "[REDACTED]") {
		t.Fatalf("content = %q, want a redaction marker", cands[0].Content)
	}
}

func TestExtractMemoriesLLMDropsTransientInstructions(t *testing.T) {
	input := "这次先用 yarn 安装依赖，临时把端口改成 8080"
	payload := memoryJSON(strings.Join([]string{
		`{"category":"fact_decision","content":"这次先用 yarn 安装依赖","scope":"project"}`,
		`{"category":"practice_pitfall","content":"临时把端口改成 8080","scope":"project"}`,
	}, ","))
	cands, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{UserInput: input})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands) != 0 {
		t.Fatalf("candidates = %+v, want none for one-off instructions", cands)
	}
}

func TestExtractMemoriesLLMRejectsMalformedJSON(t *testing.T) {
	_, err := ExtractMemoriesLLM(context.Background(), stubCompleter(`{"memories": [`), MemoryExtractionRequest{UserInput: "记住：使用 pnpm"})
	if err == nil {
		t.Fatal("expected malformed JSON to be an error so the caller can degrade")
	}
}

func TestExtractAndStoreMemoriesMergesAndSupersedes(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("OpenMemoryIndex: %v", err)
	}
	old := "本项目使用 npm 作为包管理器"
	if _, _, err := idx.AddWithOptions(cwd, MemoryCandidate{Content: old, Scope: "project", Domain: "convention", Tags: "auto,convention"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	_ = idx.Close()

	payload := memoryJSON(`{"category":"fact_decision","content":"本项目改用 pnpm 作为包管理器","scope":"project","supersedes":["本项目使用 npm 作为包管理器"],"importance":1.6}`)
	res := ExtractAndStoreMemories(context.Background(), MemoryExtractionOptions{
		DataDir: dataDir, Cwd: cwd, UseLLM: true, Complete: stubCompleter(payload),
	}, "这个项目改用 pnpm 作为包管理器", "")
	if res.Mode != "llm" || res.Fallback {
		t.Fatalf("result = %+v, want llm without fallback", res)
	}
	if res.Superseded != 1 {
		t.Fatalf("superseded = %d, want 1", res.Superseded)
	}

	idx, err = OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer idx.Close()
	recs, err := idx.Search(cwd, "", 20)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("rows = %d (%+v), want 1 after supersede", len(recs), recs)
	}
	if !strings.Contains(recs[0].Content, "pnpm") {
		t.Fatalf("remaining memory = %q, want the new decision", recs[0].Content)
	}
}

func TestExtractAndStoreMemoriesFallsBackOnLLMError(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	res := ExtractAndStoreMemories(context.Background(), MemoryExtractionOptions{
		DataDir: dataDir, Cwd: cwd, UseLLM: true,
		Complete: func(context.Context, string, string) (string, error) {
			return "", errors.New("provider down")
		},
	}, "记住：本项目使用 pnpm 作为包管理器", "")
	if res.Mode != "heuristic" || !res.Fallback {
		t.Fatalf("result = %+v, want heuristic fallback", res)
	}
	recs, err := SearchPersistentMemory(dataDir, cwd, "pnpm", 5)
	if err != nil {
		t.Fatalf("SearchPersistentMemory: %v", err)
	}
	if len(recs) == 0 {
		t.Fatal("heuristic fallback did not persist the memory")
	}
}

func TestRememberTurnAsyncTimeoutFallsBack(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	slow := func(ctx context.Context, _, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	start := time.Now()
	done := RememberTurnAsync(context.Background(), MemoryExtractionOptions{
		DataDir: dataDir, Cwd: cwd, UseLLM: true, Complete: slow, Timeout: 80 * time.Millisecond,
	}, "记住：本项目使用 pnpm 作为包管理器", "")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RememberTurnAsync did not finish")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("timeout was not honored: %v", elapsed)
	}
	recs, err := SearchPersistentMemory(dataDir, cwd, "pnpm", 5)
	if err != nil {
		t.Fatalf("SearchPersistentMemory: %v", err)
	}
	if len(recs) == 0 {
		t.Fatal("timed-out LLM pass did not degrade to the heuristic")
	}
}

func TestRememberTurnAsyncIsolatesPanic(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	done := RememberTurnAsync(context.Background(), MemoryExtractionOptions{
		DataDir: dataDir, Cwd: cwd, UseLLM: true,
		Complete: func(context.Context, string, string) (string, error) {
			panic("explode")
		},
	}, "记住：本项目使用 pnpm 作为包管理器", "")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("panicking completer blocked the pass")
	}
	recs, err := SearchPersistentMemory(dataDir, cwd, "pnpm", 5)
	if err != nil {
		t.Fatalf("SearchPersistentMemory: %v", err)
	}
	if len(recs) == 0 {
		t.Fatal("panic was not contained into the heuristic fallback")
	}
}

func TestConsolidateDropsDuplicatesAndExpired(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("OpenMemoryIndex: %v", err)
	}
	defer idx.Close()
	shared := "项目统一使用 2 空格缩进"
	if _, _, err := idx.AddWithOptions("", MemoryCandidate{Content: shared, Scope: "global"}); err != nil {
		t.Fatalf("global seed: %v", err)
	}
	if _, _, err := idx.AddWithOptions(cwd, MemoryCandidate{Content: shared, Scope: "project"}); err != nil {
		t.Fatalf("project seed: %v", err)
	}
	if _, _, err := idx.AddWithOptions(cwd, MemoryCandidate{
		Content: "本周使用 feature 分支", Scope: "project", ExpiresAt: time.Now().Add(-time.Hour).UnixMilli(),
	}); err != nil {
		t.Fatalf("expired seed: %v", err)
	}
	rep, err := idx.Consolidate(cwd)
	if err != nil {
		t.Fatalf("Consolidate: %v", err)
	}
	if rep.Duplicates != 1 || rep.Expired != 1 {
		t.Fatalf("report = %+v, want 1 duplicate and 1 expired", rep)
	}
	recs, err := idx.Search(cwd, "", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(recs) != 1 || recs[0].Scope != "global" {
		t.Fatalf("remaining = %+v, want the single global row", recs)
	}
}

func TestApplySupersedesKeepsOtherScopes(t *testing.T) {
	// Cross-scope supersedes are allowed, but a non-preference candidate must
	// still be unable to retire a preference stored in another scope.
	dataDir, cwd := t.TempDir(), t.TempDir()
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("OpenMemoryIndex: %v", err)
	}
	defer idx.Close()
	global := "用户偏好使用 tabs 缩进"
	if _, _, err := idx.AddWithOptions("", MemoryCandidate{Content: global, Scope: "global", Domain: "preference", Tags: "preference"}); err != nil {
		t.Fatalf("global seed: %v", err)
	}
	n, err := idx.ApplySupersedes(cwd, MemoryCandidate{Scope: "project", Content: "本项目使用空格缩进"}, []string{global})
	if err != nil {
		t.Fatalf("ApplySupersedes: %v", err)
	}
	if n != 0 {
		t.Fatalf("non-preference candidate deleted %d global preference rows", n)
	}
	recs, err := idx.Search(cwd, "", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("rows = %d, want the global preference intact", len(recs))
	}
}

func TestExtractMemoriesLLMRejectsEnvStyleSecrets(t *testing.T) {
	input := strings.Join([]string{
		"环境变量 OPENAI_API_KEY=abcdef1234567890",
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"数据库 password is hunter2secret",
	}, "\n")
	payload := memoryJSON(strings.Join([]string{
		`{"category":"fact_decision","content":"环境变量 OPENAI_API_KEY=abcdef1234567890","scope":"project","tags":["OPENAI_API_KEY=abcdef1234567890"]}`,
		`{"category":"fact_decision","content":"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY","scope":"project"}`,
		`{"category":"practice_pitfall","content":"数据库 password is hunter2secret","scope":"project"}`,
		`{"category":"fact_decision","content":"my_api_key=lowercaseSecret123","scope":"project"}`,
	}, ","))
	cands, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{UserInput: input})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	for _, c := range cands {
		for _, leaked := range []string{"abcdef1234567890", "wJalrXUtnFEMI", "hunter2secret", "lowercaseSecret123", "ghp_", "sk-"} {
			if strings.Contains(c.Content, leaked) || strings.Contains(c.Tags, leaked) {
				t.Fatalf("secret %q leaked into %q (tags %q)", leaked, c.Content, c.Tags)
			}
		}
		if strings.Contains(strings.ToLower(c.Tags), "openai_api_key") {
			t.Fatalf("secret-bearing tag survived: %q", c.Tags)
		}
	}
	if len(cands) != 4 {
		t.Fatalf("candidates = %d (%+v), want 4 redacted statements", len(cands), cands)
	}
}

func TestExtractMemoriesLLMDropsSecretEvidence(t *testing.T) {
	input := "记住 OPENAI_API_KEY=abcdef1234567890，以后都用 pnpm"
	payload := memoryJSON(`{"category":"user_preference","content":"用户偏好 pnpm","scope":"global","evidence":"OPENAI_API_KEY=abcdef1234567890"}`)
	cands, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{UserInput: input})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands) != 0 {
		t.Fatalf("candidates = %+v, want the secret evidence item dropped", cands)
	}
}

func TestExtractMemoriesLLMRejectsWeakEvidence(t *testing.T) {
	input := "这个项目的安装方式有点奇怪"
	payload := memoryJSON(`{"category":"user_preference","content":"用户偏好使用 yarn 而不是 pnpm","scope":"global","evidence":"的"}`)
	cands, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{UserInput: input})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands) != 0 {
		t.Fatalf("one-character evidence was accepted: %+v", cands)
	}

	// Traceable but unrelated evidence must not justify a fabricated preference.
	input = "以后都用 tabs 缩进"
	payload = memoryJSON(`{"category":"user_preference","content":"用户偏好使用 vim 编辑器","scope":"global","evidence":"以后都用 tabs 缩进"}`)
	cands, err = ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{UserInput: input})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands) != 0 {
		t.Fatalf("unrelated evidence was accepted: %+v", cands)
	}

	// A matching statement with shared tokens is accepted.
	payload = memoryJSON(`{"category":"user_preference","content":"用户偏好 tabs 缩进","scope":"global","evidence":"以后都用 tabs 缩进"}`)
	cands, err = ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{UserInput: input})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands) != 1 {
		t.Fatalf("candidates = %+v, want the supported preference", cands)
	}
}

func TestApplySupersedesIsNarrowAndPreferenceSafe(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("OpenMemoryIndex: %v", err)
	}
	defer idx.Close()
	seed := []MemoryCandidate{
		{Content: "小程序端使用 rpx 单位", Scope: "project", Domain: "fact", Tags: "auto,fact"},
		{Content: "管理后台使用 rem 单位", Scope: "project", Domain: "fact", Tags: "auto,fact"},
		{Content: "用户偏好 rem 单位写样式", Scope: "project", Domain: "preference", Tags: "auto,preference", Importance: 1.6},
	}
	for _, c := range seed {
		if _, _, err := idx.AddWithOptions(cwd, c); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	fact := MemoryCandidate{Content: "前端统一使用 vw 单位", Scope: "project", Domain: "fact", Tags: "auto,fact", Importance: 1.5}

	// Short, approximate target must not sweep related rows.
	if n, err := idx.ApplySupersedes(cwd, fact, []string{"rem 单位"}); err != nil || n != 0 {
		t.Fatalf("short target deleted %d rows (err=%v), want 0", n, err)
	}
	// A non-preference candidate must never retire a preference.
	if n, err := idx.ApplySupersedes(cwd, fact, []string{"用户偏好 rem 单位写样式"}); err != nil || n != 0 {
		t.Fatalf("fact retired a preference: %d (err=%v)", n, err)
	}
	// A preference with higher importance may replace it by exact match.
	pref := MemoryCandidate{Content: "用户偏好 vw 单位写样式", Scope: "project", Domain: "preference", Tags: "auto,preference", Importance: 1.9}
	if n, err := idx.ApplySupersedes(cwd, pref, []string{"用户偏好 rem 单位写样式"}); err != nil || n != 1 {
		t.Fatalf("preference supersede = %d (err=%v), want 1", n, err)
	}
	recs, err := idx.Search(cwd, "", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("rows = %d (%+v), want the two unrelated rows", len(recs), recs)
	}
}

func TestApplySupersedesCapsDeletions(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("OpenMemoryIndex: %v", err)
	}
	defer idx.Close()
	seed := []string{
		"统一使用 rem 单位换算（场景甲）",
		"统一使用 rem 单位换算（场景甲），小程序端也要跟随缩放",
		"统一使用 rem 单位换算（场景甲），管理后台表格同步调整",
		"统一使用 rem 单位换算（场景甲），字体大小按设计稿等比处理",
		"统一使用 rem 单位换算（场景甲），间距与圆角一并换算",
	}
	for i, content := range seed {
		if _, err := idx.db.Exec(
			`INSERT INTO memories(scope, project_key, content, norm_content, tags, created_at, importance)
			 VALUES ('project', ?, ?, ?, 'auto,fact', ?, 1.2)`,
			projectMemoryKey(cwd), content, normalizeMemoryContent(content), time.Now().UnixMilli()+int64(i),
		); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	candidate := MemoryCandidate{Content: "统一改用 vw 单位换算", Scope: "project", Domain: "decision", Tags: "auto,llm,fact_decision", Importance: 2}
	n, err := idx.ApplySupersedes(cwd, candidate, []string{"统一使用 rem 单位换算（场景甲）"})
	if err != nil {
		t.Fatalf("ApplySupersedes: %v", err)
	}
	if n != memoryMaxSupersedesPerCandidate {
		t.Fatalf("deleted %d rows, want the cap %d", n, memoryMaxSupersedesPerCandidate)
	}
	recs, err := idx.Search(cwd, "", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(recs) != len(seed)-memoryMaxSupersedesPerCandidate {
		t.Fatalf("rows = %d, want %d surviving", len(recs), len(seed)-memoryMaxSupersedesPerCandidate)
	}
}

func TestQuietTurnRunsPeriodicConsolidation(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("OpenMemoryIndex: %v", err)
	}
	shared := "项目统一使用 2 空格缩进"
	if _, _, err := idx.AddWithOptions("", MemoryCandidate{Content: shared, Scope: "global"}); err != nil {
		t.Fatalf("global seed: %v", err)
	}
	if _, _, err := idx.AddWithOptions(cwd, MemoryCandidate{Content: shared, Scope: "project"}); err != nil {
		t.Fatalf("project seed: %v", err)
	}
	_ = idx.Close()

	key := memoryConsolidateKey(MemoryExtractionOptions{DataDir: dataDir, Cwd: cwd})
	memoryConsolidateMu.Lock()
	memoryConsolidatedAt[key] = 0
	memoryConsolidateMu.Unlock()

	res := ExtractAndStoreMemories(context.Background(), MemoryExtractionOptions{DataDir: dataDir, Cwd: cwd}, "今天天气不错", "")
	if res.Candidates != 0 {
		t.Fatalf("quiet turn produced candidates: %+v", res)
	}
	idx, err = OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer idx.Close()
	recs, err := idx.Search(cwd, "", 10)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(recs) != 1 || recs[0].Scope != "global" {
		t.Fatalf("quiet consolidation left %+v, want the global row only", recs)
	}
}

func TestMemoryExtractionRunnerLifecycle(t *testing.T) {
	runner := NewMemoryExtractionRunner(1)
	if !runner.Register() {
		t.Fatal("Register on a fresh runner failed")
	}
	runner.Shutdown()
	if runner.Register() {
		t.Fatal("Register succeeded after Shutdown")
	}
	runner.Done()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := runner.Wait(ctx); err != nil {
		t.Fatalf("Wait after Done: %v", err)
	}

	// A registered pass is tracked until it finishes.
	runner = NewMemoryExtractionRunner(1)
	done := RememberTurnAsync(context.Background(), MemoryExtractionOptions{
		DataDir: t.TempDir(), Cwd: t.TempDir(), Runner: runner,
	}, "记住：本项目使用 pnpm 作为包管理器", "")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("tracked pass did not finish")
	}
	if err := runner.Wait(ctx); err != nil {
		t.Fatalf("Wait after pass: %v", err)
	}
}
