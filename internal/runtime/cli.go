package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	fctx "github.com/Mirelth/Mirelth-Forge/internal/context"
	"github.com/Mirelth/Mirelth-Forge/internal/diff"
	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/snapshot"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const InteractiveHelp = `Forge · Powered by Mirelth-Synth v8.0 交互命令：
  /plan                       切换到 Plan（只读规划）模式
  /build                      切换到 Build（可读写执行）模式
  /tree                       查看非线性会话分支树
  /fork <分支> [节点id]        从当前或指定节点分叉新分支
  /checkout <分支|节点>        切换活跃对话分支/节点
  /undo [编号] [--keep-chat]   回滚快照（默认同步回退对话树，并保留原分支）
  /checkpoints                列出本会话快照
  /diff                       显示工作区彩色 git diff
  /allow [规则] [--save]       查看/新增授权规则（支持 allow:/ask:/deny: 与 web_fetch:<域名>）
  /deny <规则> [--block] [--save] 撤销授权规则，或新增拒绝黑名单规则
  /memory [add|global|clear]  查看或管理跨会话持久记忆（MEMORY.md）
  /at <关键词>                 模糊补全工作区文件（对话中可直接输入 @路径 自动展开）
  /image <图片路径>            挂载多模态图片到下一条消息（也支持 @shot.png）
  /mcp / /mcp-trust           查看或信任项目级 .forge/mcp.json（tools/resources/prompts）
  /hooks / /hooks-trust       查看或信任项目级 .forge/hooks.json（PreToolUse / PostToolUse）
  /skills                     查看已发现的 Agent Skills（~/.forge/skills 与 .forge/skills）
  /lsp                        查看支持的多语言常驻 LSP（TS/JS/Py/Go/Rust）
  /wasm / /wasm-trust         查看或信任钉扎 .forge/wasm/ 下的 Ed25519 签名 WASM 插件
  /agents                     列出内置与自定义子代理角色（.forge/agents/*.md）
  /team <目标>                启动多角色子代理团队（规划→并行执行→交叉审查→交付；别名 /swarm）
  /team board                 查看子代理团队实时状态与共享消息板（别名 /swarm board）
  /team apply <成员>          将隔离 Worktree 子代理的改动经快照保护后合回主工作区
  /debate <议题>              启动 Synth v8.0 多代理正反辩论论证架构决策
  /setup                      打开环境配置向导（服务商 / API Key / 地址 / 上下文长度 / 思考强度）
  /thinking [off|low|medium|high] 查看或切换思考强度
  /context [32k|64k|128k|200k|1M] 查看或设置上下文长度
  /model [名称]                查看或切换模型
  /models [服务商]             查看内置模型目录与 Token/Cache 定价
  /provider <名称>             切换模型商（12+ Synth Provider）
  /clear                      清空屏幕对话视图（保留后台会话树）
  /quit                       退出`

func PromptInteractiveConfirm(in io.Reader, out io.Writer) tools.ConfirmFunc {
	br := bufio.NewReader(in)
	var mu sync.Mutex
	return func(req tools.ApprovalPrompt) tools.ApprovalChoice {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(out, "\n\x1b[33;1m⚠ 需要授权：%s %s\x1b[0m\n", req.ToolName, req.Detail)
		if req.Preview != "" {
			lines := strings.Split(req.Preview, "\n")
			if len(lines) > 20 {
				lines = append(lines[:20], fmt.Sprintf("… 省略其余 %d 行", len(lines)-20))
			}
			for _, l := range lines {
				fmt.Fprintf(out, "  %s\n", l)
			}
		}
		ruleHint := "a 本次不记忆"
		saveHint := ""
		if req.Rule != nil {
			ruleHint = fmt.Sprintf("a 本会话允许 %s", req.Rule.Label)
			saveHint = " / s 持久化到项目"
		}
		fmt.Fprintf(out, "\x1b[33m[y]允许 / [n]拒绝 / [%s]%s > \x1b[0m", ruleHint, saveHint)
		line, _ := br.ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		switch ans {
		case "y", "yes", "":
			return tools.ChoiceYes
		case "a", "always":
			return tools.ChoiceAlways
		case "s", "save":
			return tools.ChoicePersist
		default:
			return tools.ChoiceNo
		}
	}
}

func RunInteractive(ctx context.Context, cfg config.Config, initialPrompt string, initialImages []string) int {
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: PromptInteractiveConfirm(os.Stdin, os.Stderr),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "启动失败：%v\n", err)
		return 1
	}
	defer eng.Close()

	fmt.Printf("\x1b[1mForge · Powered by Mirelth-Synth %s\x1b[0m · %s / %s · 模式: \x1b[36m%s\x1b[0m · 会话: %s\n",
		synth.Version, eng.Cfg.Provider, eng.Cfg.Model, eng.Cfg.Mode, eng.Tree.ID)
	fmt.Printf("工作目录: %s（输入 /help 查看全部命令，支持 @文件 模糊引用）\n", eng.Cfg.Cwd)
	if w := config.Warning(eng.Cfg); w != "" {
		fmt.Fprintf(os.Stderr, "\x1b[33m[warn] %s\x1b[0m\n", w)
	}
	if notice := mcpext.PendingProjectNotice(eng.Cfg); notice != "" {
		fmt.Fprintf(os.Stderr, "\x1b[33m[mcp] %s（可用 /mcp-trust 信任）\x1b[0m\n", notice)
	}
	if wnotice := security.PendingWASMNotice(eng.Cfg.DataDir, filepath.Join(eng.Cfg.Cwd, ".forge", "wasm")); wnotice != "" {
		fmt.Fprintf(os.Stderr, "\x1b[33m[wasm] %s\x1b[0m\n", wnotice)
	}

	pendingImages := append([]string(nil), initialImages...)
	runInput := func(text string) {
		out, err := eng.RunTurn(ctx, text, pendingImages,
			func(tok string) { fmt.Print(tok) },
			func(th string) { fmt.Fprintf(os.Stderr, "\x1b[90m[thought] %s\x1b[0m", th) },
			func(kind, info string) {
				if kind == "call" {
					fmt.Fprintf(os.Stderr, "\n\x1b[36m[tool] %s\x1b[0m\n", info)
				}
			},
		)
		pendingImages = nil
		fmt.Println()
		if out != nil {
			for _, w := range out.Warnings {
				fmt.Fprintf(os.Stderr, "\x1b[33m[ref] %s\x1b[0m\n", w)
			}
			if out.SnapshotID > 0 {
				fmt.Fprintf(os.Stderr, "\x1b[90m✓ 已建快照 #%d（/undo %d 可回滚文件与对话）\x1b[0m\n", out.SnapshotID, out.SnapshotID)
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "\x1b[31m[error] %v\x1b[0m\n", err)
		}
	}

	if strings.TrimSpace(initialPrompt) != "" {
		runInput(initialPrompt)
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for {
		fmt.Printf("\n\x1b[36mforge[%s|%s]>\x1b[0m ", eng.Cfg.Mode, eng.Tree.CurrentBranch)
		if !sc.Scan() {
			break
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "!") {
			cmdText := strings.TrimSpace(strings.TrimPrefix(line, "!"))
			if cmdText != "" {
				fmt.Println(RunQuickShell(ctx, eng, cmdText))
			}
			continue
		}
		if strings.HasPrefix(line, "/") {
			if cmdSpec, expanded, ok := ExpandCustomCommand(eng.Cfg.Cwd, eng.Cfg.DataDir, line); ok {
				fmt.Printf("\x1b[90m[command /%s (%s)]\x1b[0m\n", cmdSpec.Name, cmdSpec.Source)
				runInput(expanded)
				continue
			}
			out, quit := ExecuteSlash(ctx, eng, line, &pendingImages)
			if out != "" {
				fmt.Println(out)
			}
			if quit {
				break
			}
			continue
		}
		runInput(line)
	}
	return 0
}

// RunQuickShell executes a local `!cmd` directly in eng.Cfg.Cwd and injects its
// output into the active session tree + Synth memory so the model sees it on the next turn.
func RunQuickShell(ctx context.Context, eng *Engine, command string) string {
	command = strings.TrimSpace(command)
	if command == "" {
		return ""
	}
	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var c *exec.Cmd
	if goruntime.GOOS == "windows" {
		c = exec.CommandContext(runCtx, "cmd.exe", "/d", "/v:off", "/c", command)
	} else {
		c = exec.CommandContext(runCtx, "/bin/sh", "-c", command)
	}
	c.Dir = eng.Cfg.Cwd
	var buf bytes.Buffer
	c.Stdout = &buf
	c.Stderr = &buf
	err := c.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	body := strings.TrimSpace(buf.String())
	if body == "" {
		body = "(无输出)"
	}
	if trunc, ok := textutil.TruncateBytes(body, 8000); ok {
		body = trunc + "\n…(输出已截断)"
	}
	note := fmt.Sprintf("$ %s  [exit %d]\n%s", command, exitCode, body)
	if eng.Tree != nil {
		eng.Tree.Append("user", "<local-shell-output>\n"+note+"\n</local-shell-output>", "", 0)
		_ = eng.SyncMemoryFromTree(ctx)
		_ = eng.Tree.Save(eng.Cfg.DataDir)
	}
	return note
}

// ExecuteSlash executes a slash command against eng and returns printable output
// along with whether the session should exit. Shared by both the full-screen TUI
// and the plain-line fallback REPL.
func ExecuteSlash(ctx context.Context, eng *Engine, raw string, pendingImages *[]string) (string, bool) {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(raw), "/"))
	if len(fields) == 0 {
		return "", false
	}
	cmd := strings.ToLower(fields[0])
	args := fields[1:]
	argStr := strings.TrimSpace(strings.Join(args, " "))
	var out strings.Builder

	switch cmd {
	case "quit", "exit", "q":
		_ = eng.Tree.Save(eng.Cfg.DataDir)
		return "", true
	case "help", "?":
		out.WriteString(InteractiveHelp)
	case "clear":
		out.WriteString("已清空屏幕显示（当前会话树与快照仍保留）。")
	case "compact":
		summary, n, saved, err := eng.Compact(ctx, argStr)
		if err != nil {
			fmt.Fprintf(&out, "压缩失败：%v", err)
			return out.String(), false
		}
		fmt.Fprintf(&out, "✓ 已语义压缩 %d 条早期消息，释放约 %d tokens（完整历史已归档至 pre-compact-* 分支）。\n\n摘要预览：\n%s", n, saved, summary)
	case "cost", "usage":
		u := eng.UsageSnapshot()
		fmt.Fprintf(&out, "Token 用量：输入 %d · 输出 %d · 合计 %d",
			u.InputTokens, u.OutputTokens, u.InputTokens+u.OutputTokens)
		if u.CacheReadTokens > 0 || u.CacheCreationTokens > 0 {
			hitPct := 0
			if u.InputTokens > 0 {
				hitPct = (u.CacheReadTokens * 100) / u.InputTokens
			}
			fmt.Fprintf(&out, "\nPrompt Cache：命中 %d（%d%%）· 写入 %d",
				u.CacheReadTokens, hitPct, u.CacheCreationTokens)
		}
		fmt.Fprintf(&out, "\n上下文窗口：约 %s / %s（%d%%）\n估算费用：$%.4f",
			config.FormatContextLength(u.ContextTokens), config.FormatContextLength(u.ContextLimit), u.ContextPct, u.CostUSD)
	case "resume", "sessions":
		if argStr == "" {
			list, err := session.ListSessions(eng.Cfg.DataDir, eng.Cfg.Cwd, 15)
			if err != nil {
				fmt.Fprintf(&out, "读取历史会话失败：%v", err)
				return out.String(), false
			}
			if len(list) == 0 {
				list, _ = session.ListSessions(eng.Cfg.DataDir, "", 15)
			}
			if len(list) == 0 {
				out.WriteString("暂无已保存的历史会话。")
				return out.String(), false
			}
			out.WriteString("历史会话列表（执行 /resume <id> 或 /resume latest 恢复）：")
			for _, s := range list {
				curMark := "  "
				if s.ID == eng.Tree.ID {
					curMark = "* "
				}
				fmt.Fprintf(&out, "\n%s%-18s  %s  [%s|%d条]  %s",
					curMark, s.ID, time.UnixMilli(s.UpdatedAt).Format("01-02 15:04"), s.CurrentBranch, s.NodeCount, s.Title)
			}
			return out.String(), false
		}
		var loaded *session.Tree
		var err error
		if strings.EqualFold(argStr, "latest") || strings.EqualFold(argStr, "last") {
			loaded, err = session.LatestSession(eng.Cfg.DataDir, eng.Cfg.Cwd)
		} else {
			loaded, err = session.Load(eng.Cfg.DataDir, argStr)
		}
		if err != nil {
			fmt.Fprintf(&out, "恢复会话失败：%v", err)
			return out.String(), false
		}
		if err := eng.ResumeSession(ctx, loaded); err != nil {
			fmt.Fprintf(&out, "恢复会话失败：%v", err)
			return out.String(), false
		}
		fmt.Fprintf(&out, "✓ 已恢复会话 %s（分支 %s，共 %d 节点）：%s", loaded.ID, loaded.CurrentBranch, len(loaded.Nodes), loaded.Title)
	case "tasks":
		if eng.Tasks == nil {
			out.WriteString("当前未启用后台任务管理器。")
			return out.String(), false
		}
		if len(args) == 0 {
			out.WriteString(eng.Tasks.RenderSummary())
			return out.String(), false
		}
		sub := strings.ToLower(args[0])
		if (sub == "output" || sub == "log" || sub == "logs") && len(args) >= 2 {
			info, body, err := eng.Tasks.Output(args[1], 60)
			if err != nil {
				fmt.Fprintf(&out, "查看失败：%v", err)
			} else {
				fmt.Fprintf(&out, "[%s | %s | exit=%d] %s\n%s", info.ID, info.Status, info.ExitCode, info.Command, body)
			}
			return out.String(), false
		}
		if sub == "kill" && len(args) >= 2 {
			if err := eng.Tasks.Kill(args[1]); err != nil {
				fmt.Fprintf(&out, "终止失败：%v", err)
			} else {
				fmt.Fprintf(&out, "✓ 已终止后台任务 %s", args[1])
			}
			return out.String(), false
		}
		out.WriteString("用法：/tasks | /tasks output <id> | /tasks kill <id>")
	case "todo":
		if eng.Todos == nil {
			out.WriteString("当前未启用任务清单。")
			return out.String(), false
		}
		out.WriteString(eng.Todos.Render())
	case "commands":
		cmds := ListCustomCommands(eng.Cfg.Cwd, eng.Cfg.DataDir)
		if len(cmds) == 0 {
			out.WriteString("未发现自定义命令（可在 .forge/commands/<名称>.md 或 ~/.forge/commands/<名称>.md 创建，支持 $ARGUMENTS 占位符）。")
			return out.String(), false
		}
		out.WriteString("已发现的自定义斜杠命令：")
		for _, c := range cmds {
			fmt.Fprintf(&out, "\n  /%-14s [%s] %s", c.Name, c.Source, c.Description)
		}
	case "plan":
		eng.Cfg.Mode = config.ModePlan
		_ = eng.RebuildAgent()
		out.WriteString("已切换到 Plan 模式（只读分析与规划，拦截写操作）。")
	case "build":
		eng.Cfg.Mode = config.ModeBuild
		_ = eng.RebuildAgent()
		out.WriteString("已切换到 Build 模式（允许读写与命令执行）。")
	case "tree":
		out.WriteString(strings.TrimRight(eng.Tree.RenderTree(), "\n"))
	case "fork":
		if len(args) == 0 {
			out.WriteString("用法：/fork <分支名> [节点id]")
			return out.String(), false
		}
		from := ""
		if len(args) > 1 {
			from = args[1]
		}
		if err := eng.Tree.Fork(args[0], from); err != nil {
			fmt.Fprintf(&out, "分叉失败：%v", err)
		} else {
			_ = eng.RebuildAgent()
			_ = eng.SyncMemoryFromTree(ctx)
			fmt.Fprintf(&out, "已创建并切换到分支 %s（HEAD=%s）", eng.Tree.CurrentBranch, eng.Tree.HeadID)
		}
	case "checkout":
		if argStr == "" {
			out.WriteString("用法：/checkout <分支名|节点id>")
			return out.String(), false
		}
		if err := eng.Tree.Checkout(argStr); err != nil {
			fmt.Fprintf(&out, "切换失败：%v", err)
		} else {
			_ = eng.RebuildAgent()
			_ = eng.SyncMemoryFromTree(ctx)
			fmt.Fprintf(&out, "已切换到分支 %s（HEAD=%s）", eng.Tree.CurrentBranch, eng.Tree.HeadID)
		}
	case "checkpoints":
		list := eng.Snapshots.List()
		if len(list) == 0 {
			out.WriteString("本会话还没有快照。")
			return out.String(), false
		}
		for i, s := range list {
			if i > 0 {
				out.WriteByte('\n')
			}
			fmt.Fprintf(&out, "  #%d  %s  %s", s.ID, time.UnixMilli(s.CreatedAt).Format("15:04:05"), s.Label)
		}
	case "undo":
		keepChat := false
		id := 0
		for _, a := range args {
			if a == "--keep-chat" {
				keepChat = true
			} else if n, err := strconv.Atoi(a); err == nil && n > 0 {
				id = n
			}
		}
		if id == 0 {
			list := eng.Snapshots.List()
			if len(list) > 0 {
				id = list[len(list)-1].ID
			}
		}
		msg, err := eng.Snapshots.Restore(id)
		if err != nil {
			fmt.Fprintf(&out, "回滚失败：%v", err)
			return out.String(), false
		}
		out.WriteString(msg)
		if !keepChat && id > 0 {
			if head, rerr := eng.Tree.RollbackToSnapshot(id); rerr == nil {
				_ = eng.RebuildAgent()
				_ = eng.SyncMemoryFromTree(ctx)
				fmt.Fprintf(&out, "\n对话树已同步回退到 %s（原路径保留在分支 undo-%d）。", head, id)
			}
		}
		_ = eng.Tree.Save(eng.Cfg.DataDir)
	case "diff":
		c := exec.Command("git", "diff", "--no-color")
		c.Dir = eng.Cfg.Cwd
		var buf bytes.Buffer
		c.Stdout = &buf
		if err := c.Run(); err != nil || buf.Len() == 0 {
			out.WriteString("(没有未提交的 git diff)")
		} else {
			out.WriteString(strings.TrimRight(diff.Colorize(buf.String()), "\n"))
		}
	case "allow":
		if len(args) == 0 {
			rules := eng.Policy.List()
			if len(rules) == 0 {
				out.WriteString("(当前无自定义授权规则)")
				return out.String(), false
			}
			for i, r := range rules {
				if i > 0 {
					out.WriteByte('\n')
				}
				eff := r.Effect
				if eff == "" {
					eff = security.EffectAllow
				}
				fmt.Fprintf(&out, "  [%s] %s (%s)", eff, r.Label, r.Scope)
			}
			return out.String(), false
		}
		persist := false
		var parts []string
		for _, a := range args {
			if a == "--save" {
				persist = true
			} else {
				parts = append(parts, a)
			}
		}
		rule, err := security.ParseRule(strings.Join(parts, " "))
		if err != nil {
			fmt.Fprintf(&out, "无效规则：%v", err)
			return out.String(), false
		}
		rule.Scope = security.ScopeSession
		if persist {
			if err := security.SavePersistentRule(eng.Cfg, security.ScopeProject, *rule); err != nil {
				fmt.Fprintf(&out, "持久化失败：%v", err)
				return out.String(), false
			}
			rule.Scope = security.ScopeProject
		}
		eng.Policy.Remember(*rule)
		fmt.Fprintf(&out, "已添加规则：[%s] %s（%s）", rule.Effect, rule.Label, rule.Scope)
	case "deny":
		if argStr == "" {
			out.WriteString("用法：/deny <规则> [--block] [--save]（例如 /deny web_fetch:*.evil.com --block --save）")
			return out.String(), false
		}
		persist := false
		block := false
		var parts []string
		for _, a := range args {
			switch a {
			case "--save":
				persist = true
				block = true
			case "--block":
				block = true
			default:
				parts = append(parts, a)
			}
		}
		rawRule := strings.Join(parts, " ")
		rule, err := security.ParseRule(rawRule)
		if err != nil {
			fmt.Fprintf(&out, "无效规则：%v", err)
			return out.String(), false
		}
		if !block && eng.Policy.Forget(rule.Label) {
			fmt.Fprintf(&out, "已撤销授权规则：%s", rule.Label)
			return out.String(), false
		}
		rule.Effect = security.EffectDeny
		rule.Scope = security.ScopeSession
		if persist {
			if err := security.SavePersistentRule(eng.Cfg, security.ScopeProject, *rule); err != nil {
				fmt.Fprintf(&out, "持久化失败：%v", err)
				return out.String(), false
			}
			rule.Scope = security.ScopeProject
		}
		eng.Policy.Remember(*rule)
		fmt.Fprintf(&out, "已加入拒绝黑名单：%s（%s）", rule.Label, rule.Scope)
	case "memory":
		if len(args) == 0 {
			mem := session.LoadPersistentMemory(eng.Cfg.DataDir, eng.Cfg.Cwd, 8000)
			if mem == "" {
				out.WriteString("暂无跨会话持久记忆（可用 /memory add <内容> 或 /memory global <内容> 添加）。")
			} else {
				out.WriteString(mem)
			}
			return out.String(), false
		}
		sub := strings.ToLower(args[0])
		switch sub {
		case "add", "project":
			text := strings.TrimSpace(strings.Join(args[1:], " "))
			p, err := session.AppendPersistentMemory(eng.Cfg.DataDir, eng.Cfg.Cwd, "project", text)
			if err != nil {
				fmt.Fprintf(&out, "保存失败：%v", err)
			} else {
				_ = eng.RebuildAgent()
				fmt.Fprintf(&out, "✓ 已写入项目长期记忆（%s）", p)
			}
		case "global":
			text := strings.TrimSpace(strings.Join(args[1:], " "))
			p, err := session.AppendPersistentMemory(eng.Cfg.DataDir, eng.Cfg.Cwd, "global", text)
			if err != nil {
				fmt.Fprintf(&out, "保存失败：%v", err)
			} else {
				_ = eng.RebuildAgent()
				fmt.Fprintf(&out, "✓ 已写入全局长期记忆（%s）", p)
			}
		case "clear":
			scope := "project"
			if len(args) > 1 {
				scope = args[1]
			}
			if err := session.ClearPersistentMemory(eng.Cfg.DataDir, eng.Cfg.Cwd, scope); err != nil {
				fmt.Fprintf(&out, "清理失败：%v", err)
			} else {
				_ = eng.RebuildAgent()
				fmt.Fprintf(&out, "✓ 已清理 %s 持久记忆", scope)
			}
		default:
			p, err := session.AppendPersistentMemory(eng.Cfg.DataDir, eng.Cfg.Cwd, "project", argStr)
			if err != nil {
				fmt.Fprintf(&out, "保存失败：%v", err)
			} else {
				_ = eng.RebuildAgent()
				fmt.Fprintf(&out, "✓ 已写入项目长期记忆（%s）", p)
			}
		}
	case "at":
		hits := fctx.Complete(eng.Cfg.Cwd, argStr, 15)
		if len(hits) == 0 {
			out.WriteString("没有匹配文件。")
		} else {
			for i, h := range hits {
				if i > 0 {
					out.WriteByte('\n')
				}
				out.WriteString("  @" + h)
			}
		}
	case "image":
		if argStr == "" {
			fmt.Fprintf(&out, "当前待发送图片：%v", *pendingImages)
			return out.String(), false
		}
		if _, abs, err := fctx.LoadImagePart(eng.Cfg.Cwd, argStr, true); err != nil {
			fmt.Fprintf(&out, "加载图片失败：%v", err)
		} else {
			*pendingImages = append(*pendingImages, abs)
			fmt.Fprintf(&out, "已挂载图片：%s", abs)
		}
	case "mcp":
		if len(eng.MCP.Status) == 0 {
			out.WriteString("未配置 MCP 服务器（~/.forge/mcp.json 或 .forge/mcp.json）。")
		} else {
			for i, s := range eng.MCP.Status {
				if i > 0 {
					out.WriteByte('\n')
				}
				out.WriteString("  " + s)
			}
		}
	case "mcp-trust":
		if mcpext.TrustProject(eng.Cfg) {
			eng.ReloadMCP(ctx)
			out.WriteString("已信任项目 .forge/mcp.json 并重新连接。")
		} else {
			out.WriteString("没有待信任的项目 MCP 配置。")
		}
	case "hooks":
		pre, post := tools.LoadActiveHooks(eng.Cfg)
		if notice := tools.PendingHooksNotice(eng.Cfg); notice != "" {
			out.WriteString(notice + "\n")
		}
		if len(pre) == 0 && len(post) == 0 {
			out.WriteString("未启用任何工具钩子（配置路径：~/.forge/hooks.json 或 .forge/hooks.json）。")
		} else {
			fmt.Fprintf(&out, "已启用钩子：PreToolUse=%d · PostToolUse=%d", len(pre), len(post))
			for _, h := range pre {
				fmt.Fprintf(&out, "\n  [Pre]  matcher=%q  cmd=%s", h.Matcher, h.Command)
			}
			for _, h := range post {
				fmt.Fprintf(&out, "\n  [Post] matcher=%q  cmd=%s", h.Matcher, h.Command)
			}
		}
	case "hooks-trust":
		if tools.TrustProjectHooks(eng.Cfg) {
			out.WriteString("已按 SHA-256 信任项目 .forge/hooks.json（文件内容变更后信任将自动失效）。")
		} else {
			out.WriteString("没有待信任的项目 .forge/hooks.json 配置。")
		}
	case "instructions-trust":
		if security.TrustProjectInstructions(eng.Cfg) {
			_ = eng.RebuildAgent()
			out.WriteString("已按 SHA-256 信任项目指令文件（AGENTS.md / FORGE.md / CLAUDE.md）并刷新系统提示词。")
		} else {
			out.WriteString("没有待信任的项目指令文件。")
		}
	case "audit":
		limit := 15
		if len(args) > 0 {
			if n, err := strconv.Atoi(args[0]); err == nil && n > 0 && n <= 100 {
				limit = n
			}
		}
		if eng.Audit == nil || eng.Audit.Path() == "" {
			out.WriteString("当前未启用安全审计日志。")
		} else if raw, err := os.ReadFile(eng.Audit.Path()); err != nil {
			out.WriteString("暂无审计记录（尚未执行工具调用）。")
		} else {
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			start := 0
			if len(lines) > limit {
				start = len(lines) - limit
			}
			fmt.Fprintf(&out, "最近 %d 条安全审计日志（%s）：", len(lines)-start, eng.Audit.Path())
			for _, l := range lines[start:] {
				out.WriteString("\n  " + l)
			}
		}
	case "feedback":
		if len(args) == 0 {
			out.WriteString("用法：/feedback <good|bad> [备注说明]")
			return out.String(), false
		}
		rating := strings.ToLower(strings.TrimSpace(args[0]))
		if rating != "good" && rating != "bad" {
			out.WriteString("评分仅支持 good 或 bad，例如：/feedback bad 修改遗漏了边界测试")
			return out.String(), false
		}
		note := strings.TrimSpace(strings.Join(args[1:], " "))
		p, err := ExportHumanFeedback(eng, rating, note)
		if err != nil {
			fmt.Fprintf(&out, "保存人工反馈失败：%v", err)
		} else {
			fmt.Fprintf(&out, "✓ 已将脱敏后的对话轨迹与人工评分（%s）写入：%s", rating, p)
		}
	case "skills":
		skills := tools.LoadSkills(eng.Cfg.Cwd, eng.Cfg.DataDir)
		if len(skills) == 0 {
			out.WriteString("未发现 Agent Skills（存放路径：~/.forge/skills/<名称>/SKILL.md 或 .forge/skills/<名称>/SKILL.md）。")
		} else {
			out.WriteString("已发现 Agent Skills（模型可通过 use_skill 按需加载）：")
			for _, s := range skills {
				fmt.Fprintf(&out, "\n  %-18s [%s] %s", s.Name, s.Source, s.Description)
			}
		}
	case "lsp":
		out.WriteString("支持常驻 LSP 扩展名：" + strings.Join(lsp.SupportedExtensions(), ", "))
	case "wasm":
		_, pinned := security.LoadTrustedWASMKeys(eng.Cfg.DataDir)
		if notice := security.PendingWASMNotice(eng.Cfg.DataDir, filepath.Join(eng.Cfg.Cwd, ".forge", "wasm")); notice != "" {
			out.WriteString(notice + "\n")
		}
		if len(eng.WASM.Tools) == 0 {
			fmt.Fprintf(&out, "未加载签名 WASM 工具（已钉扎公钥 %d 个；存放目录：.forge/wasm/*.wasm + .meta.json）。", len(pinned))
		} else {
			fmt.Fprintf(&out, "已加载 WASM 工具（%d 个，已钉扎公钥 %d 个）：", len(eng.WASM.Tools), len(pinned))
			for _, t := range eng.WASM.Tools {
				fmt.Fprintf(&out, "\n  %s - %s", t.Name(), t.Description())
			}
		}
	case "wasm-trust":
		wasmDir := filepath.Join(eng.Cfg.Cwd, ".forge", "wasm")
		names, fps, err := security.TrustProjectWASMDir(eng.Cfg.DataDir, wasmDir)
		if err != nil {
			fmt.Fprintf(&out, "信任 WASM 插件失败：%v", err)
			return out.String(), false
		}
		loaded, errs := eng.ReloadWASM(ctx)
		fmt.Fprintf(&out, "✓ 已验证签名并钉扎 %d 个公钥（%s），已加载 %d 个 WASM 工具：%s",
			len(fps), strings.Join(fps, ", "), len(loaded), strings.Join(names, ", "))
		if len(errs) > 0 {
			fmt.Fprintf(&out, "\n[warn] 部分插件加载异常：%v", errs)
		}
	case "agents":
		roles := team.ListRoles(eng.Cfg.Cwd, eng.Cfg.DataDir)
		out.WriteString("可用子代理角色（支持在 ~/.forge/agents/*.md 或 .forge/agents/*.md 自定义）：")
		for _, r := range roles {
			perm := "只读"
			if !r.ReadOnly {
				if r.Worktree {
					perm = "可写·Worktree隔离"
				} else {
					perm = "可写"
				}
			}
			extra := ""
			if r.Model != "" {
				extra += " · model=" + r.Model
			}
			if r.Thinking != "" {
				extra += " · thinking=" + string(r.Thinking)
			}
			fmt.Fprintf(&out, "\n  %-14s [%s | %s%s]  %s", r.Name, perm, r.Source, extra, r.Description)
		}
	case "team", "swarm":
		if len(args) == 0 || strings.EqualFold(args[0], "board") || strings.EqualFold(args[0], "status") {
			out.WriteString(team.RenderBoard(eng.TeamBoard.Snapshot()))
			return out.String(), false
		}
		if strings.EqualFold(args[0], "clear") {
			eng.TeamBoard.Clear()
			out.WriteString("已清空子代理团队看板。")
			return out.String(), false
		}
		if strings.EqualFold(args[0], "apply") {
			if len(args) < 2 {
				out.WriteString("用法：/team apply <成员名>（可先用 /team board 查看成员）")
				return out.String(), false
			}
			msg, _, err := eng.ApplyTeamWorkerPatch(ctx, args[1])
			if err != nil {
				fmt.Fprintf(&out, "合回失败：%v", err)
			} else {
				out.WriteString(msg)
			}
			return out.String(), false
		}
		report, err := eng.RunTeam(ctx, argStr)
		if err != nil {
			fmt.Fprintf(&out, "子代理团队执行失败：%v", err)
		} else {
			out.WriteString(report)
		}
	case "debate":
		if argStr == "" {
			out.WriteString("用法：/debate <架构或技术选型议题>")
			return out.String(), false
		}
		report, err := eng.RunDebate(ctx, argStr)
		if err != nil {
			fmt.Fprintf(&out, "多代理辩论失败：%v", err)
		} else {
			out.WriteString(report)
		}
	case "setup", "config":
		fmt.Fprintf(&out, "当前环境配置：\n  服务商: %s\n  接口地址: %s\n  模型: %s\n  上下文长度: %s (%d tokens)\n  思考强度: %s\n  API Key: %s\n提示：在全屏 TUI 中输入 /setup 或按 Ctrl+G 可打开可视化引导向导。",
			eng.Cfg.Provider, eng.Cfg.BaseURL, eng.Cfg.Model,
			config.FormatContextLength(eng.Cfg.ContextLength), eng.Cfg.ContextLength,
			eng.Cfg.ThinkingEffort,
			func() string {
				if eng.Cfg.APIKey == "" {
					return "(未配置)"
				}
				return "已配置"
			}())
	case "thinking", "effort":
		if argStr == "" {
			fmt.Fprintf(&out, "当前思考强度：%s（可选：off / low / medium / high）", eng.Cfg.ThinkingEffort)
			return out.String(), false
		}
		level, ok := config.ParseThinkingEffort(argStr)
		if !ok {
			fmt.Fprintf(&out, "无效的思考强度：%s（支持 off / low / medium / high）", argStr)
			return out.String(), false
		}
		next := eng.Cfg
		next.ThinkingEffort = level
		if err := eng.ApplyConfig(next, true, false); err != nil {
			fmt.Fprintf(&out, "切换思考强度失败：%v", err)
		} else {
			fmt.Fprintf(&out, "已切换思考强度为 %s（已保存到配置）", level)
		}
	case "context", "ctx":
		if argStr == "" {
			fmt.Fprintf(&out, "当前上下文长度：%s（%d tokens，例如 /context 128k）", config.FormatContextLength(eng.Cfg.ContextLength), eng.Cfg.ContextLength)
			return out.String(), false
		}
		n, ok := config.ParseContextLength(argStr)
		if !ok {
			fmt.Fprintf(&out, "无效的上下文长度：%s（示例：32k / 64k / 128k / 200k / 1M）", argStr)
			return out.String(), false
		}
		next := eng.Cfg
		next.ContextLength = n
		if err := eng.ApplyConfig(next, true, false); err != nil {
			fmt.Fprintf(&out, "设置上下文长度失败：%v", err)
		} else {
			fmt.Fprintf(&out, "已设置上下文长度为 %s（%d tokens，已保存到配置）", config.FormatContextLength(n), n)
		}
	case "model":
		if argStr == "" {
			fmt.Fprintf(&out, "当前模型：%s", eng.Cfg.Model)
			return out.String(), false
		}
		if err := eng.SetProviderAndModel("", argStr); err != nil {
			fmt.Fprintf(&out, "切换失败：%v", err)
		} else {
			fmt.Fprintf(&out, "已切换模型：%s", argStr)
		}
	case "models":
		out.WriteString(config.FormatModelCatalog(argStr))
	case "provider":
		if argStr == "" {
			fmt.Fprintf(&out, "当前服务商：%s", eng.Cfg.Provider)
			return out.String(), false
		}
		if err := eng.SetProviderAndModel(argStr, ""); err != nil {
			fmt.Fprintf(&out, "切换失败：%v", err)
		} else {
			fmt.Fprintf(&out, "已切换到 %s / %s", eng.Cfg.Provider, eng.Cfg.Model)
		}
	default:
		fmt.Fprintf(&out, "未知命令 /%s，输入 /help 查看帮助。", cmd)
	}
	return out.String(), false
}

func RunOnce(ctx context.Context, cfg config.Config, prompt string, images []string) int {
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			fmt.Fprintf(os.Stderr, "[denied] 非交互模式拒绝 %s %s（自动授权请加 --yes）\n", req.ToolName, req.Detail)
			return tools.ChoiceNo
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] %v\n", err)
		return 1
	}
	defer eng.Close()

	out, err := eng.RunTurn(ctx, prompt, images,
		func(tok string) { fmt.Print(tok) },
		nil,
		func(kind, info string) {
			if kind == "call" {
				fmt.Fprintf(os.Stderr, "[tool] %s\n", info)
			}
		},
	)
	fmt.Println()
	if out != nil {
		for _, w := range out.Warnings {
			fmt.Fprintf(os.Stderr, "[warn] %s\n", w)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] %v\n", err)
		return 1
	}
	return 0
}

func isLoopbackListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	h := strings.ToLower(strings.Trim(host, "[]"))
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func ServeAGUI(ctx context.Context, cfg config.Config, addr, token string) int {
	if token == "" {
		token = strings.TrimSpace(os.Getenv("FORGE_AGUI_TOKEN"))
	}
	if token == "" {
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
			fmt.Fprintln(os.Stderr, "[security] 未设置 --agui-token / FORGE_AGUI_TOKEN，已自动收敛监听地址为 "+addr)
		} else if !isLoopbackListenAddr(addr) {
			fmt.Fprintf(os.Stderr, "拒绝在非回环地址 %s 上无认证启动 AG-UI 服务；请设置 --agui-token 或 FORGE_AGUI_TOKEN\n", addr)
			return 1
		}
	}

	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			return tools.ChoiceNo
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "初始化 AG-UI 服务失败：%v\n", err)
		return 1
	}
	defer eng.Close()

	srv := &http.Server{
		Addr:              addr,
		Handler:           eng.NewAGUIMuxWithAuth(token),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	fmt.Printf("Forge · Powered by Mirelth-Synth %s AG-UI SSE 服务监听于 http://%s/agui\n", synth.Version, addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "AG-UI 服务异常：%v\n", err)
		return 1
	}
	return 0
}

// RunSelftest executes offline self-verification across all 4 strategic directions and Synth v8.0 wiring.
func RunSelftest(ctx context.Context) int {
	fmt.Println("Forge (Powered by Mirelth-Synth v8.0) 离线自检（无需 API key / 无需联网）")
	tmp, err := os.MkdirTemp("", "forge-go-selftest-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "创建临时目录失败：%v\n", err)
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
	check("路径沙箱阻止越界", escErr != nil, "")
	check("双语义命令分析识别 POSIX 注入与危险参数",
		security.AnalyzeCommand(`echo "$(rm -rf .)"`, "linux").HasOperators &&
			security.BashNeedsSnapshot("env FOO=1 rm -rf x") &&
			!security.BashNeedsSnapshot("git -C . status"), "")

	// 2. Persistent permissions & project trust
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: home, Yes: true})
	_ = security.SavePersistentRule(cfg, security.ScopeProject, security.ApprovalRule{Tool: "write", Pattern: "src/**"})
	pol := security.NewPolicy(config.ApprovalWrites)
	skipped := pol.LoadPersistent(cfg)
	check("权限持久化与项目信任加载", !skipped && pol.Matches("write_file", map[string]any{"path": "src/a.go"}), "")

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
	check("Synth Ed25519 + wazero WASM 沙箱执行", werr == nil && wres != nil && strings.Contains(wres.Content, "wasm-audit-digest"), "")

	// 4. Colored Diff + @file + Multimodal
	u := diff.Unified("main.go", "a\n", "b\n", 1)
	check("彩色 Unified Diff 生成", strings.Contains(diff.Colorize(u), "\x1b[32m+b"), u)
	msg, refs, _, merr := fctx.BuildUserMessage(cwd, "看 @main.go 和 @shot.png", nil)
	check("@文件引用展开与多模态图片加载", merr == nil && len(refs) == 2 && msg.HasMultimodal(), "")

	// 5. Nonlinear session tree + snapshots
	st := snapshot.NewStore(cwd, home, "st1")
	s1, serr := st.Create("snap1")
	_ = os.WriteFile(filepath.Join(cwd, "main.go"), []byte("broken"), 0o644)
	_, rerr := st.Restore(s1.ID)
	curMain, _ := os.ReadFile(filepath.Join(cwd, "main.go"))
	tree := session.NewTree(cwd)
	tree.Append("user", "u1", "", 0)
	tree.Append("assistant", "a1", "", s1.ID)
	_, rbErr := tree.RollbackToSnapshot(s1.ID)
	check("快照回滚与非线性会话树同步回退", serr == nil && rerr == nil && string(curMain) == "package main\nfunc main() {}\n" && rbErr == nil, "")

	// 6. Plan/Build gate & Engine EventsSeq & AG-UI handler
	planCfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: home, Mode: config.ModePlan, Yes: true})
	eng, eerr := NewEngine(ctx, planCfg, EngineOptions{})
	if eerr == nil {
		defer eng.Close()
		exec := synth.NewToolExecutor(eng.Registry)
		planWrite, _ := exec.Execute(ctx, &synth.ToolFunctionCall{ID: "1", Name: "write_file", Args: `{"path":"p.txt","content":"x"}`})
		turnOut, turnErr := eng.RunTurn(ctx, "hello", nil, nil, nil, nil)
		check("Plan 模式拦截写操作 + Synth EventsSeq 跑通", planWrite.IsError && turnErr == nil && turnOut.Answer != "", "")

		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		eng.NewAGUIMux().ServeHTTP(rec, req)
		check("AG-UI /healthz 与路由挂载就绪", rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), `"service":"forge"`), rec.Body.String())
	} else {
		check("Plan 模式拦截写操作 + Synth EventsSeq 跑通", false, eerr.Error())
		check("AG-UI /healthz 与路由挂载就绪", false, eerr.Error())
	}

	// 7. LSP extension table
	_, hasGo := lsp.SpecFor("a.go")
	_, hasRs := lsp.SpecFor("a.rs")
	check("多语言 LSP 支持 TS/JS/Py/Go/Rust", hasGo && hasRs, "")

	fmt.Printf("\n  %d/%d 项通过\n", passed, passed+failed)
	if failed > 0 {
		return 1
	}
	return 0
}
