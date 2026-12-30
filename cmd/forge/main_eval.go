package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/eval"
	"github.com/Mirelth/Mirelth-Forge/internal/ternui"
)

// resolveJudgeConfig decouples the LLM judge from the tested agent when
// --eval-judge-provider/--eval-judge-model are supplied, removing self-judging
// bias.
func resolveJudgeConfig(cfg config.Config, providerOverride, modelOverride string) (config.Config, string) {
	providerOverride = strings.ToLower(strings.TrimSpace(providerOverride))
	modelOverride = strings.TrimSpace(modelOverride)
	if providerOverride != "" && !strings.EqualFold(providerOverride, cfg.Provider) {
		loaded := config.Load(config.Overrides{
			Provider: providerOverride,
			Model:    modelOverride,
			Cwd:      cfg.Cwd,
			DataDir:  cfg.DataDir,
			Yes:      true,
		})
		return loaded, loaded.Model
	}
	judgeCfg := cfg
	if modelOverride != "" {
		judgeCfg.Model = modelOverride
	}
	return judgeCfg, judgeCfg.Model
}

// runEvalCompare implements `forge --eval-compare <A> <B>`: a native Tern
// regression table when a surface is available, Markdown diff otherwise.
func runEvalCompare(ctx context.Context, baselinePath, currentPath string, opts cliOptions) int {
	baseRep, berr := eval.LoadSuiteReport(baselinePath)
	if berr != nil {
		fmt.Fprintf(os.Stderr, "读取 Baseline 报告失败：%v\n", berr)
		return 1
	}
	curRep, cerr := eval.LoadSuiteReport(currentPath)
	if cerr != nil {
		fmt.Fprintf(os.Stderr, "读取 Current 报告失败：%v\n", cerr)
		return 1
	}
	cmp := eval.CompareReports(baseRep, curRep)
	if surfaceEnabled(opts) {
		if st, err := os.Stdout.Stat(); err == nil && (st.Mode()&os.ModeCharDevice) != 0 {
			if ran, code := ternui.RunEvalCompare(ctx, baseRep, curRep, version); ran {
				if code != 0 {
					return code
				}
				if len(cmp.Regressions) > 0 {
					return 1
				}
				return 0
			}
		}
	}
	fmt.Println(cmp.RenderMarkdown())
	if len(cmp.Regressions) > 0 {
		return 1
	}
	return 0
}

// runEval implements `forge --eval`.
func runEval(ctx context.Context, cfg config.Config, opts cliOptions) int {
	suiteName, cases, serr := eval.SuiteByName(opts.evalSuite)
	if serr != nil {
		fmt.Fprintln(os.Stderr, serr)
		return 1
	}
	if opts.evalCase != "" {
		var filtered []eval.EvalCase
		for _, c := range cases {
			if c.ID == opts.evalCase {
				filtered = append(filtered, c)
			}
		}
		if len(filtered) == 0 {
			fmt.Fprintf(os.Stderr, "未找到评测用例 %q\n", opts.evalCase)
			return 1
		}
		cases = filtered
	}
	runOpts := eval.RunOptions{
		Concurrency: opts.evalWorkers,
		Runs:        opts.evalRuns,
		Progress:    os.Stderr,
		TraceDir:    opts.evalTraceDir,
	}
	if opts.evalScripted {
		// Scripted eval is fully offline; never require a real API key.
		cfg.Provider = "demo"
		cfg.Model = "synth-demo"
		cfg.APIKey = ""
		cfg.BaseURL = ""
		runOpts.Factory = eval.ScriptedEngineFactory
	}
	if opts.evalJudge && !opts.evalScripted {
		judgeCfg, judgeModel := resolveJudgeConfig(cfg, opts.evalJudgeProvider, opts.evalJudgeModel)
		jp, jerr := config.BuildProvider(judgeCfg)
		if jerr != nil || jp == nil {
			fmt.Fprintf(os.Stderr, "初始化评测裁判失败：%v\n", jerr)
			return 1
		}
		runOpts.Judge = eval.NewLLMJudge(jp, judgeModel)
	}
	var rep eval.SuiteReport
	usedSurface := false
	if surfaceEnabled(opts) {
		if st, err := os.Stdout.Stat(); err == nil && (st.Mode()&os.ModeCharDevice) != 0 {
			rep, usedSurface = ternui.RunEval(ctx, suiteName, cfg, cases, runOpts, version)
		}
	}
	if !usedSurface {
		rep = eval.RunSuiteWithOptions(ctx, suiteName, cfg, cases, runOpts)
	}
	fmt.Println(rep.RenderMarkdown())
	if opts.evalJSON != "" {
		if raw, jerr := rep.MarshalJSONBytes(); jerr != nil {
			fmt.Fprintf(os.Stderr, "序列化 Eval JSON 失败：%v\n", jerr)
			return 1
		} else if werr := os.WriteFile(opts.evalJSON, append(raw, '\n'), 0o600); werr != nil {
			fmt.Fprintf(os.Stderr, "写入 Eval JSON 失败：%v\n", werr)
			return 1
		}
	}
	if rep.Passed < rep.Total {
		return 1
	}
	return 0
}
