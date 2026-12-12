package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// newRunCodeTool implements programmatic tool use: one call can run a whole
// script (loops, parsing, file transforms) instead of dozens of tool round
// trips. It is opt-in via --run-code / FORGE_RUN_CODE=1 because it executes
// host interpreters.
func newRunCodeTool(cfg *config.Config, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "run_code",
		desc:     "执行一段脚本完成多步操作（数据处理、批量文件变换、计算），只产生一次工具往返。语言支持 python（默认）/ node / bash。脚本只能访问工作目录，禁止联网；返回 stdout+stderr 与退出码。",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"language":{"type":"string","enum":["python","node","bash"],"description":"脚本语言，默认 python"},
				"code":{"type":"string","description":"要执行的脚本内容"},
				"timeout":{"type":"integer","description":"超时秒数（默认 60，上限 300）"}
			},
			"required":["code"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			code, _ := strArg(args, "code")
			if strings.TrimSpace(code) == "" {
				return synth.NewToolErrorResult("缺少 code 参数"), nil
			}
			lang, _ := strArg(args, "language")
			lang = strings.ToLower(strings.TrimSpace(lang))
			if lang == "" {
				lang = "python"
			}
			timeout := intArg(args, "timeout", 60)
			if timeout < 1 {
				timeout = 1
			} else if timeout > 300 {
				timeout = 300
			}

			ext := ".py"
			var argv []string
			switch lang {
			case "python":
				py, err := exec.LookPath("python")
				if err != nil {
					if py3, e2 := exec.LookPath("python3"); e2 == nil {
						py = py3
					} else {
						return synth.NewToolErrorResult("未找到 python 解释器"), nil
					}
				}
				argv = []string{py}
			case "node":
				node, err := exec.LookPath("node")
				if err != nil {
					return synth.NewToolErrorResult("未找到 node 解释器"), nil
				}
				ext = ".mjs"
				argv = []string{node}
			case "bash":
				spec := currentShell()
				ext = ".sh"
				if spec.Kind == "cmd" {
					return synth.NewToolErrorResult("当前平台没有可用的 bash；改用 language=python 或安装 Git Bash"), nil
				}
				argv = []string{spec.Path}
			default:
				return synth.NewToolErrorResult("不支持的 language：" + lang), nil
			}

			dir, err := os.MkdirTemp("", "forge-run-code-*")
			if err != nil {
				return synth.NewToolErrorResult("创建临时目录失败：" + err.Error()), nil
			}
			defer os.RemoveAll(dir)
			script := filepath.Join(dir, "script"+ext)
			if err := os.WriteFile(script, []byte(code), 0o600); err != nil {
				return synth.NewToolErrorResult("写入脚本失败：" + err.Error()), nil
			}
			argv = append(argv, script)

			runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
			defer cancel()
			cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
			cmd.Dir = cfg.Cwd
			cmd.Env = security.SanitizeChildEnv(os.Environ())
			configureProcessTree(cmd)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			runErr := cmd.Run()
			exit := 0
			if runErr != nil {
				if ee, ok := runErr.(*exec.ExitError); ok {
					exit = ee.ExitCode()
				} else {
					exit = -1
				}
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "[exit %d] language=%s", exit, lang)
			if stdout.Len() > 0 {
				sb.WriteString("\n" + textutil.DecodeConsoleOutput(stdout.Bytes()))
			}
			if stderr.Len() > 0 {
				sb.WriteString("\n[stderr]\n" + textutil.DecodeConsoleOutput(stderr.Bytes()))
			}
			if runCtx.Err() == context.DeadlineExceeded {
				fmt.Fprintf(&sb, "\n[超时 %ds，已终止]", timeout)
			}
			out := strings.TrimSpace(sb.String())
			if trunc, ok := textutil.TruncateBytes(out, 16000); ok {
				out = trunc + "\n…(输出已截断)"
			}
			if runErr != nil {
				return &synth.ToolResult{Content: out, IsError: true}, nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

// runCodeEnabled reports whether the opt-in run_code tool is enabled.
func runCodeEnabled(cfg *config.Config) bool {
	if cfg != nil && cfg.RunCode {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_RUN_CODE"))) {
	case "1", "on", "true", "yes":
		return true
	}
	return false
}
