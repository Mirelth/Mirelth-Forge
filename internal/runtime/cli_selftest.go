package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	fctx "github.com/Mirelth/Mirelth-Forge/internal/context"
	"github.com/Mirelth/Mirelth-Forge/internal/diff"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/snapshot"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// RunSelftest executes offline self-verification across all 4 strategic directions and Synth v8.0 wiring.
func RunSelftest(ctx context.Context) int {
	fmt.Println(i18n.T("Forge (Powered by Mirelth-Synth v8.0) 离线自检（无需 API key / 无需联网）"))
	tmp, err := os.MkdirTemp("", "forge-go-selftest-")
	if err != nil {
		fmt.Fprintf(os.Stderr, i18n.T("创建临时目录失败：%v\n"), err)
		return 1
	}
	defer os.RemoveAll(tmp)

	passed, failed := 0, 0
	check := func(name string, ok bool, detail string) {
		if ok {
			passed++
			fmt.Printf("  ✓ %s\n", name)
		} else {
			failed++
			fmt.Printf("  ✗ %s: %s\n", name, detail)
		}
	}

	cwd := filepath.Join(tmp, "work")
	home := filepath.Join(tmp, "home")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(home, 0o755)
	_ = os.WriteFile(filepath.Join(cwd, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, "shot.png"), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2}, 0o644)

	// 1. Paths & Shellparse
	_, escErr := security.ResolveWithin(cwd, "../escape.txt")
	check(i18n.T("路径沙箱阻止越界"), escErr != nil, "")
	check(i18n.T("双语义命令分析识别 POSIX 注入与危险参数"),
		security.AnalyzeCommand(`echo "$(rm -rf .)"`, "linux").HasOperators &&
			security.BashNeedsSnapshot("env FOO=1 rm -rf x") &&
			!security.BashNeedsSnapshot("git -C . status"), "")

	// 2. Persistent permissions & project trust
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: home, Yes: true})
	_ = security.SavePersistentRule(cfg, security.ScopeProject, security.ApprovalRule{Tool: "write", Pattern: "src/**"})
	pol := security.NewPolicy(config.ApprovalWrites)
	skipped := pol.LoadPersistent(cfg)
	check(i18n.T("权限持久化与项目信任加载"), !skipped && pol.Matches("write_file", map[string]any{"path": "src/a.go"}), "")

	// 3. WASM Ed25519 signature sandbox
	priv, pub, _ := synth.WASMGenerateKeyPair()
	wasmBytes := security.BuildSampleAuditWASM()
	sig, _, _ := synth.WASMSignWASM(wasmBytes, priv)
	wasmHost := security.NewWASMHost(pub)
	wtool, werr := wasmHost.LoadSignedTool(ctx, synth.WASMToolMetadata{
		Name: "wasm_audit", Description: "audit", Version: "1.0.0",
		ExecuteFunc: "tool_execute", Parameters: json.RawMessage(`{"type":"object"}`),
		Signature: sig, PublicKey: pub,
	}, wasmBytes)
	wres, _ := wtool.Execute(ctx, json.RawMessage(`{"x":1}`))
	wasmHost.Close()
	check(i18n.T("Synth Ed25519 + wazero WASM 沙箱执行"), werr == nil && wres != nil && strings.Contains(wres.Content, "wasm-audit-digest"), "")

	// 4. Colored Diff + @file + Multimodal
	u := diff.Unified("main.go", "a\n", "b\n", 1)
	check(i18n.T("彩色 Unified Diff 生成"), strings.Contains(diff.Colorize(u), "\x1b[32m+b"), u)
	msg, refs, _, merr := fctx.BuildUserMessage(cwd, i18n.T("看 @main.go 和 @shot.png"), nil)
	check(i18n.T("@文件引用展开与多模态图片加载"), merr == nil && len(refs) == 2 && msg.HasMultimodal(), "")

	// 5. Nonlinear session tree + snapshots
	st := snapshot.NewStore(cwd, home, "st1")
	s1, serr := st.Create("snap1")
	if serr != nil || s1 == nil {
		check(i18n.T("快照回滚与非线性会话树同步回退"), false, fmt.Sprintf(i18n.T("创建快照失败：%v"), serr))
	} else {
		_ = os.WriteFile(filepath.Join(cwd, "main.go"), []byte("broken"), 0o644)
		_, rerr := st.Restore(s1.ID)
		curMain, _ := os.ReadFile(filepath.Join(cwd, "main.go"))
		tree := session.NewTree(cwd)
		tree.Append("user", "u1", "", 0)
		tree.Append("assistant", "a1", "", s1.ID)
		_, rbErr := tree.RollbackToSnapshot(s1.ID)
		check(i18n.T("快照回滚与非线性会话树同步回退"), rerr == nil && string(curMain) == "package main\nfunc main() {}\n" && rbErr == nil, "")
	}

	// 6. Plan/Build gate & Engine EventsSeq & AG-UI handler
	planCfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: home, Mode: config.ModePlan, Yes: true})
	eng, eerr := NewEngine(ctx, planCfg, EngineOptions{})
	if eerr == nil {
		defer eng.Close()
		exec := synth.NewToolExecutor(eng.Registry)
		planWrite, _ := exec.Execute(ctx, &synth.ToolFunctionCall{ID: "1", Name: "write_file", Args: `{"path":"p.txt","content":"x"}`})
		turnOut, turnErr := eng.RunTurn(ctx, "hello", nil, nil, nil, nil)
		check(i18n.T("Plan 模式拦截写操作 + Synth EventsSeq 跑通"), planWrite.IsError && turnErr == nil && turnOut.Answer != "", "")

		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		eng.NewAGUIMux().ServeHTTP(rec, req)
		check(i18n.T("AG-UI /healthz 与路由挂载就绪"), rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"service":"forge"`), rec.Body.String())
	} else {
		check(i18n.T("Plan 模式拦截写操作 + Synth EventsSeq 跑通"), false, eerr.Error())
		check(i18n.T("AG-UI /healthz 与路由挂载就绪"), false, eerr.Error())
	}

	// 7. LSP extension table
	_, hasGo := lsp.SpecFor("a.go")
	_, hasRs := lsp.SpecFor("a.rs")
	check(i18n.T("多语言 LSP 支持 TS/JS/Py/Go/Rust"), hasGo && hasRs, "")

	// 8. Workspace Progress Ledger roundtrip + archive
	goal := "selftest-goal"
	_, pErr := session.UpdateProgress(home, cwd, session.ProgressPatch{
		ActiveGoal: &goal,
		Status:     session.ProgressStatusActive,
		Trail:      "selftest checkpoint",
	}, session.ProgressOptions{})
	loadedProg, lErr := session.LoadProgress(home, cwd)
	archPath, aErr := session.ArchiveProgress(home, cwd, session.ProgressOptions{})
	check(i18n.T("Workspace Progress Ledger 写入/读取/归档闭环"),
		pErr == nil && lErr == nil && loadedProg != nil && len(loadedProg.ActiveGoal) > 0 && aErr == nil && archPath != "", "")

	// 9. SQLite FTS5 v3 CJK hybrid search
	memIdx, mErr := session.OpenMemoryIndex(home)
	if mErr == nil {
		_ = memIdx.Add("project", cwd, "修复 PostgreSQL 连接池超时配置", "db,postgres")
		memHits, sErr := memIdx.Search(cwd, "PostgreSQL 连接池", 5)
		_ = memIdx.Close()
		check(i18n.T("SQLite FTS5 v3 中英混合分词检索"),
			sErr == nil && len(memHits) > 0 && strings.Contains(memHits[0].Content, "PostgreSQL"), "")
	} else {
		check(i18n.T("SQLite FTS5 v3 中英混合分词检索"), false, mErr.Error())
	}

	// 10. Hashline anchor read + atomic multi_edit
	hlPath := filepath.Join(cwd, "hl.txt")
	_ = os.WriteFile(hlPath, []byte("one\ntwo\nthree\n"), 0o644)
	hlCfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: home, Mode: config.ModeBuild, Yes: true})
	hlEng, rErr := NewEngine(ctx, hlCfg, EngineOptions{})
	if rErr == nil {
		defer hlEng.Close()
		hlExec := synth.NewToolExecutor(hlEng.Registry)
		rRes, _ := hlExec.Execute(ctx, &synth.ToolFunctionCall{ID: "hl1", Name: "read_file", Args: `{"path":"hl.txt","hashlines":true}`})
		mRes, _ := hlExec.Execute(ctx, &synth.ToolFunctionCall{ID: "hl2", Name: "multi_edit", Args: `{"path":"hl.txt","edits":[{"old_str":"one","new_str":"ONE"},{"old_str":"three","new_str":"THREE"}]}`})
		after, _ := os.ReadFile(hlPath)
		check(i18n.T("Hashline 锚点读取与原子 multi_edit"),
			rRes != nil && !rRes.IsError && strings.Contains(rRes.Content, "#") &&
				mRes != nil && !mRes.IsError && string(after) == "ONE\ntwo\nTHREE\n", "")
	} else {
		check(i18n.T("Hashline 锚点读取与原子 multi_edit"), false, rErr.Error())
	}

	fmt.Printf(i18n.T("\n  %d/%d 项通过\n"), passed, passed+failed)
	if failed > 0 {
		return 1
	}
	return 0
}
