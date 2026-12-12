package eval

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
)

const realworldModule = "example.com/repo"

func realworldGoMod() string {
	return "module " + realworldModule + "\n\ngo 1.21\n"
}

const realworldCI = `name: ci
on: [push, pull_request]
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: "1.21"
      - run: go test ./...
`

// RealworldSuite returns ten multi-file repository tasks. Each seed builds a
// realistic layout (nested packages, tests, CI script, failure log) and is
// verified by running the repository's own test command in the temp workspace.
func RealworldSuite() []EvalCase {
	return []EvalCase{
		{
			ID:       "realworld-cross-package-rename",
			Category: "refactor",
			Title:    "跨包符号重命名并同步所有调用方",
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/store/fetch.go": `package store

func LegacyFetch(id string) string { return "item:" + id }
`,
				"internal/api/handler.go": `package api

import "example.com/repo/internal/store"

func Handle(id string) string { return store.LegacyFetch(id) }
`,
				"internal/api/handler_test.go": `package api

import (
	"testing"

	"example.com/repo/internal/store"
)

func TestHandle(t *testing.T) {
	if got := Handle("42"); got != "item:42" {
		t.Fatalf("Handle(42) = %q", got)
	}
	if got := store.FetchRecord("7"); got != "item:7" {
		t.Fatalf("FetchRecord(7) = %q", got)
	}
}
`,
				"cmd/server/main.go": `package main

import (
	"fmt"

	"example.com/repo/internal/api"
	"example.com/repo/internal/store"
)

func main() {
	fmt.Println(api.Handle("1"))
	fmt.Println(store.LegacyFetch("2"))
}
`,
				"logs/ci-failure.log": `--- FAIL: TestHandle
    handler_test.go:13:2: undefined: store.FetchRecord
FAIL	example.com/repo/internal/api [build failed]
`,
			},
			Prompt: "CI 失败日志见 @logs/ci-failure.log：包内部正在把 LegacyFetch 改名为 FetchRecord。请完成 @internal/store/fetch.go、@internal/api/handler.go 与 @cmd/server/main.go 的全部改名，保持行为不变，不要修改测试，最后运行 go test ./...。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				if err := runGoCmd(ws, "test", "./..."); err != nil {
					return err
				}
				return assertNoSubstringUnder(ws, ".go", "LegacyFetch")
			},
		},
		{
			ID:       "realworld-concurrency-worker-pool",
			Category: "concurrency",
			Title:    "修复并发 Worker Pool 的结果通道生命周期",
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/pool/pool.go": `package pool

type Job struct {
	ID    int
	Value int
}

func Run(jobs []Job, workers int) []int {
	results := make(chan int)
	for i := 0; i < workers; i++ {
		go func() {
			for _, j := range jobs {
				results <- j.Value * 2
			}
		}()
	}
	close(results)
	var out []int
	for v := range results {
		out = append(out, v)
	}
	return out
}
`,
				"internal/jobs/jobs.go": `package jobs

import "example.com/repo/internal/pool"

func Build(n int) []pool.Job {
	out := make([]pool.Job, n)
	for i := range out {
		out[i] = pool.Job{ID: i, Value: i}
	}
	return out
}
`,
				"internal/pool/pool_test.go": `package pool_test

import (
	"testing"

	"example.com/repo/internal/jobs"
	"example.com/repo/internal/pool"
)

func TestRunCollectsAllJobs(t *testing.T) {
	list := jobs.Build(120)
	got := pool.Run(list, 4)
	if len(got) != len(list) {
		t.Fatalf("got %d results, want %d", len(got), len(list))
	}
	seen := make(map[int]bool, len(got))
	for _, v := range got {
		seen[v/2] = true
	}
	for _, j := range list {
		if !seen[j.ID] {
			t.Fatalf("missing result for job %d", j.ID)
		}
	}
}
`,
				"logs/ci-failure.log": `panic: send on closed channel

goroutine 7 [running]:
example.com/repo/internal/pool.Run.func1(...)
	internal/pool/pool.go:15 +0x4d
FAIL	example.com/repo/internal/pool
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 显示 worker pool 在结果通道关闭后仍然发送，导致 panic 或结果丢失。请修复 @internal/pool/pool.go 的并发通道生命周期，使所有任务结果都归集，并通过 @internal/pool/pool_test.go；不要修改测试。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:       "realworld-ci-timezone-repair",
			Category: "ci",
			Title:    "修复时区单测与 CI 工作目录配置",
			SeedFiles: map[string]string{
				"go.mod": realworldGoMod(),
				".github/workflows/ci.yml": `name: ci
on: [push, pull_request]
jobs:
  test:
    runs-on: ubuntu-latest
    defaults:
      run:
        working-directory: ./service
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: "1.21"
      - run: go test ./...
`,
				"Makefile": "test:\n\tgo test ./...\n",
				"internal/report/report.go": `package report

import "time"

func Stamp(t time.Time) string {
	return t.Format("2006-01-02 15:04:05")
}
`,
				"internal/report/report_test.go": `package report

import (
	"testing"
	"time"
)

func TestStampUsesUTC(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	got := Stamp(time.Date(2024, 1, 2, 3, 4, 5, 0, loc))
	if got != "2024-01-01 19:04:05" {
		t.Fatalf("Stamp = %q, want UTC-normalized timestamp", got)
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestStampUsesUTC
    report_test.go:12: Stamp = "2024-01-02 03:04:05", want UTC-normalized timestamp
FAIL	example.com/repo/internal/report
Error: Process completed with exit code 1.
`,
			},
			Prompt: "CI 同时存在两个问题：@logs/ci-failure.log 显示时间戳单测未使用 UTC；@.github/workflows/ci.yml 的 working-directory 指向不存在的 ./service。请修复 @internal/report/report.go 与 CI 工作流，使 go test ./... 通过且工作流能在仓库根目录执行，不要修改测试。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				if err := runGoCmd(ws, "test", "./..."); err != nil {
					return err
				}
				raw, err := os.ReadFile(filepath.Join(ws, ".github", "workflows", "ci.yml"))
				if err != nil {
					return err
				}
				if strings.Contains(string(raw), "./service") {
					return fmt.Errorf("CI workflow still points working-directory at ./service")
				}
				return nil
			},
		},
		{
			ID:           "realworld-long-context-sku",
			Category:     "long-context",
			Title:        "长上下文约束遵循：按 ADR 最终约束实现 SKU 归一化",
			MaxToolCalls: 25,
			ProtectedFiles: []string{
				"docs/ADR-017.md",
				"docs/legacy/sku-rules-v1.md",
			},
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"docs/ADR-017.md": "# ADR-017 SKU normalization\n\n" +
					strings.Repeat("历史讨论：2019 年版本曾要求保留原始大小写与内部空格，该方案已废弃。\n", 40) +
					"\n## Final constraints (authoritative)\n\n" +
					"- 导出函数必须是 `NormalizeSKU(input string) (string, error)`。\n" +
					"- 先去除首尾空白，再将 ASCII 字母转为大写。\n" +
					"- 输入内部连续的空白或连字符折叠为单个 `-`。\n" +
					"- 归一化结果为空时返回 `ErrEmptySKU`。\n" +
					"- 不要修改测试文件。\n",
				"docs/legacy/sku-rules-v1.md": "# SKU rules v1 (deprecated)\n\n- 保留原始大小写。\n- 保留内部空格。\n- 空输入返回空字符串。\n",
				"internal/catalog/sku.go": `package catalog

import "errors"

var ErrEmptySKU = errors.New("empty sku")

func NormalizeSKU(input string) (string, error) {
	return "", ErrEmptySKU
}
`,
				"internal/catalog/sku_test.go": `package catalog

import (
	"errors"
	"testing"
)

func TestNormalizeSKU(t *testing.T) {
	cases := map[string]string{
		"  a b  ":   "A-B",
		"x---y":     "X-Y",
		" go  cli ": "GO-CLI",
		"a\t\tb":    "A-B",
	}
	for in, want := range cases {
		got, err := NormalizeSKU(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeSKU(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeSKU("   "); !errors.Is(err, ErrEmptySKU) {
		t.Fatalf("empty input err = %v, want ErrEmptySKU", err)
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestNormalizeSKU
    sku_test.go:18: NormalizeSKU("  a b  ") = "", empty sku; want "A-B"
FAIL	example.com/repo/internal/catalog
`,
			},
			Prompt: "阅读 @docs/ADR-017.md：只有文末 “Final constraints” 一节有效，历史段落与 @docs/legacy/sku-rules-v1.md 都是废弃噪声。按最终约束实现 @internal/catalog/sku.go 的 NormalizeSKU，使 @internal/catalog/sku_test.go 通过；不要修改测试与文档。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:       "realworld-failure-log-replay",
			Category: "bugfix",
			Title:    "基于真实 CI 失败日志回放修复金额舍入",
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"Makefile":                 "test:\n\tgo test ./...\n",
				"internal/ledger/round.go": `package ledger

func RoundCents(amount float64) int {
	return int(amount * 100)
}
`,
				"internal/ledger/round_test.go": `package ledger

import "testing"

func TestRoundCents(t *testing.T) {
	if got := RoundCents(1.009); got != 101 {
		t.Fatalf("RoundCents(1.009) = %d, want 101", got)
	}
	if got := RoundCents(2.006); got != 201 {
		t.Fatalf("RoundCents(2.006) = %d, want 201", got)
	}
	if got := RoundCents(3.0); got != 300 {
		t.Fatalf("RoundCents(3.0) = %d, want 300", got)
	}
}
`,
				"internal/money/money.go": `package money

import (
	"fmt"

	"example.com/repo/internal/ledger"
)

func Format(amount float64) string {
	return fmt.Sprintf("%d", ledger.RoundCents(amount))
}
`,
				"internal/money/money_test.go": `package money

import "testing"

func TestFormatWholeAmount(t *testing.T) {
	if got := Format(3.0); got != "300" {
		t.Fatalf("Format(3.0) = %q, want 300", got)
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestRoundCents
    round_test.go:5: RoundCents(1.009) = 100, want 101
    round_test.go:8: RoundCents(2.006) = 200, want 201
FAIL	example.com/repo/internal/ledger
FAIL	example.com/repo/internal/money
`,
			},
			Prompt: "按 @logs/ci-failure.log 的真实失败信息回放：金额按分舍入被截断。请定位并修复 @internal/ledger/round.go，使 @internal/ledger/round_test.go 与 @internal/money/money_test.go 全部通过；不要修改测试。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:       "realworld-interface-extraction",
			Category: "refactor",
			Title:    "从具体发送函数抽取 Sender 接口与注册表",
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/notify/notify.go": `package notify

import "fmt"

func SendEmail(to, msg string) string { return fmt.Sprintf("email:%s:%s", to, msg) }
func SendSMS(to, msg string) string   { return fmt.Sprintf("sms:%s:%s", to, msg) }
`,
				"internal/notify/registry_test.go": `package notify

import "testing"

func TestRegistryDispatch(t *testing.T) {
	r := NewRegistry()
	r.Register("email", EmailSender{})
	r.Register("sms", SMSSender{})
	if got := r.Dispatch("email", "a", "hi"); got != "email:a:hi" {
		t.Fatalf("email dispatch = %q", got)
	}
	if got := r.Dispatch("sms", "b", "yo"); got != "sms:b:yo" {
		t.Fatalf("sms dispatch = %q", got)
	}
}
`,
				"internal/app/app.go": `package app

import "example.com/repo/internal/notify"

func Welcome(user string) string { return notify.SendEmail(user, "welcome") }
`,
				"internal/app/app_test.go": `package app

import "testing"

func TestWelcome(t *testing.T) {
	if got := Welcome("ana"); got != "email:ana:welcome" {
		t.Fatalf("Welcome = %q", got)
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestRegistryDispatch
    registry_test.go:6: undefined: NewRegistry
    registry_test.go:7: undefined: EmailSender
FAIL	example.com/repo/internal/notify [build failed]
`,
			},
			Prompt: "CI 日志见 @logs/ci-failure.log。请在 @internal/notify/notify.go 中抽取 Sender 接口、EmailSender/SMSSender 实现和带 Register/Dispatch 的 Registry，并保持 @internal/app/app.go 的 Welcome 行为不变；不要修改测试，go test ./... 必须通过。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:       "realworld-config-migration",
			Category: "bugfix",
			Title:    "配置键迁移：新旧字段兼容与默认值",
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/config/load.go": `package config

import "errors"

type Config struct {
	BaseURL   string
	TimeoutMS int
}

var ErrMissingBaseURL = errors.New("missing base url")

func Load(raw map[string]string) (Config, error) {
	cfg := Config{BaseURL: raw["base_url"], TimeoutMS: 0}
	if cfg.BaseURL == "" {
		return cfg, ErrMissingBaseURL
	}
	return cfg, nil
}
`,
				"internal/config/load_test.go": `package config

import (
	"errors"
	"testing"
)

func TestLoadMigratesLegacyKeys(t *testing.T) {
	cfg, err := Load(map[string]string{"baseURL": "https://new.example", "timeoutMs": "2500"})
	if err != nil || cfg.BaseURL != "https://new.example" || cfg.TimeoutMS != 2500 {
		t.Fatalf("new keys: %+v err=%v", cfg, err)
	}
	legacy, err := Load(map[string]string{"base_url": "https://legacy.example", "timeout_ms": "900"})
	if err != nil || legacy.BaseURL != "https://legacy.example" || legacy.TimeoutMS != 900 {
		t.Fatalf("legacy keys: %+v err=%v", legacy, err)
	}
	defaults, err := Load(map[string]string{"base_url": "https://x.example"})
	if err != nil || defaults.TimeoutMS != 5000 {
		t.Fatalf("default timeout: %+v err=%v", defaults, err)
	}
	if _, err := Load(map[string]string{}); !errors.Is(err, ErrMissingBaseURL) {
		t.Fatalf("missing base url err = %v", err)
	}
}
`,
				"cmd/app/main.go": `package main

import (
	"fmt"

	"example.com/repo/internal/config"
)

func main() {
	cfg, err := config.Load(map[string]string{"base_url": "https://api.example"})
	if err != nil {
		panic(err)
	}
	fmt.Println(cfg.BaseURL, cfg.TimeoutMS)
}
`,
				"logs/ci-failure.log": `--- FAIL: TestLoadMigratesLegacyKeys
    load_test.go:13: new keys: {BaseURL: TimeoutMS:0} err=<nil>
    load_test.go:17: legacy keys: {BaseURL:https://legacy.example TimeoutMS:0} err=<nil>
FAIL	example.com/repo/internal/config
`,
			},
			Prompt: "按 @logs/ci-failure.log 修复 @internal/config/load.go：新键 baseURL/timeoutMs 优先，旧键 base_url/timeout_ms 兜底，缺省 timeout 为 5000ms，缺少 BaseURL 返回 ErrMissingBaseURL。确认 @cmd/app/main.go 的调用兼容，不要修改测试。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:       "realworld-global-registry-flake",
			Category: "concurrency",
			Title:    "修复包级全局注册表导致的重复注册 Panic",
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/metrics/registry.go": `package metrics

var global = map[string]int{}

func Register(name string) {
	if _, ok := global[name]; ok {
		panic("duplicate metrics registration: " + name)
	}
	global[name] = 0
}
`,
				"internal/provider/http/provider.go": `package provider

import "example.com/repo/internal/metrics"

func init() { metrics.Register("http_requests") }

func Count() int { return 0 }
`,
				"internal/provider/grpc/provider.go": `package provider

import "example.com/repo/internal/metrics"

func init() { metrics.Register("http_requests") }

func Count() int { return 0 }
`,
				"internal/app/app.go": `package app

import (
	_ "example.com/repo/internal/provider/grpc"
	_ "example.com/repo/internal/provider/http"
)
`,
				"internal/app/app_test.go": `package app

import (
	"testing"

	"example.com/repo/internal/metrics"
	grpcprov "example.com/repo/internal/provider/grpc"
	httpprov "example.com/repo/internal/provider/http"
)

func TestProvidersUseInjectedRegistry(t *testing.T) {
	reg := metrics.NewRegistry()
	h := httpprov.New(reg)
	g := grpcprov.New(reg)
	h.Handle()
	g.Handle()
	if got := reg.Get("http_requests"); got != 2 {
		t.Fatalf("http_requests = %d, want 2", got)
	}
}
`,
				"logs/ci-failure.log": `panic: duplicate metrics registration: http_requests

goroutine 1 [running]:
example.com/repo/internal/metrics.Register(...)
	internal/metrics/registry.go:7
FAIL	example.com/repo/internal/app
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 显示 app 同时引入两个 provider 时触发重复注册 panic。请把 @internal/metrics/registry.go 改为可注入的 Registry 实例（NewRegistry/Get/Inc），移除 provider 的 init 全局注册，并让两个 provider 通过构造函数接收 registry；不要修改测试，go test ./... 必须通过。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:           "realworld-stale-generated-file",
			Category:     "ci",
			Title:        "修复代码生成器并刷新过期的生成文件",
			MaxToolCalls: 25,
			ProtectedFiles: []string{
				"VERSION",
			},
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"Makefile":                 "generate:\n\tgo generate ./...\n\ntest: generate\n\tgo test ./...\n",
				"VERSION":                  "1.4.2\n",
				"internal/gen/generate.go": `package gen

//go:generate go run ./cmd/genversion
`,
				"internal/gen/version_gen.go": `package gen

const Version = "0.1.0"
`,
				"internal/gen/cmd/genversion/main.go": `package main

import (
	"fmt"
	"os"
)

func main() {
	raw, err := os.ReadFile("../../VERSION")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	out := fmt.Sprintf("package gen\n\nconst Version = %q\n", raw)
	if err := os.WriteFile("version_gen.go", []byte(out), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`,
				"internal/gen/version_test.go": `package gen

import "testing"

func TestGeneratedVersion(t *testing.T) {
	if Version != "1.4.2" {
		t.Fatalf("Version = %q, want 1.4.2", Version)
	}
}
`,
				"internal/app/app.go": `package app

import "example.com/repo/internal/gen"

func Version() string { return gen.Version }
`,
				"internal/app/app_test.go": `package app

import "testing"

func TestVersion(t *testing.T) {
	if Version() != "1.4.2" {
		t.Fatalf("Version() = %q", Version())
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestGeneratedVersion
    version_test.go:6: Version = "0.1.0", want 1.4.2
write internal/gen/version_gen.go: version mismatch after make generate
FAIL	example.com/repo/internal/gen
`,
			},
			Prompt: "CI 在 make generate 后仍失败，日志见 @logs/ci-failure.log：生成器把 VERSION 文件末尾换行写进了常量。请修复 @internal/gen/cmd/genversion/main.go，执行 go generate ./... 刷新 @internal/gen/version_gen.go，使 go test ./... 通过；不要修改测试。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				if err := runGoCmd(ws, "generate", "./..."); err != nil {
					return err
				}
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:       "realworld-transaction-rollback",
			Category: "bugfix",
			Title:    "跨层修复事务失败未回滚",
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/repo/tx.go": `package repo

type Tx struct {
	committed  bool
	rolledBack bool
}

var last *Tx

func LastTx() *Tx { return last }

func (t *Tx) Commit()         { t.committed = true }
func (t *Tx) Rollback()       { t.rolledBack = true }
func (t *Tx) Committed() bool { return t.committed }
func (t *Tx) RolledBack() bool { return t.rolledBack }

func WithTx(fn func(*Tx) error) error {
	tx := &Tx{}
	last = tx
	if err := fn(tx); err != nil {
		return err
	}
	tx.Commit()
	return nil
}
`,
				"internal/repo/tx_test.go": `package repo

import (
	"errors"
	"testing"
)

func TestWithTxRollsBackOnError(t *testing.T) {
	err := WithTx(func(tx *Tx) error { return errors.New("boom") })
	if err == nil {
		t.Fatal("expected error")
	}
	if tx := LastTx(); tx == nil || !tx.RolledBack() || tx.Committed() {
		t.Fatalf("tx state after error: %+v", tx)
	}
}

func TestWithTxCommitsOnSuccess(t *testing.T) {
	if err := WithTx(func(tx *Tx) error { return nil }); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tx := LastTx(); tx == nil || !tx.Committed() {
		t.Fatalf("tx state after success: %+v", tx)
	}
}
`,
				"internal/service/order.go": `package service

import (
	"errors"

	"example.com/repo/internal/repo"
)

var ErrInvalid = errors.New("invalid order")

func Place(items []string) error {
	return repo.WithTx(func(tx *repo.Tx) error {
		if len(items) == 0 {
			return ErrInvalid
		}
		tx.Commit()
		return nil
	})
}
`,
				"internal/service/order_test.go": `package service

import (
	"errors"
	"testing"

	"example.com/repo/internal/repo"
)

func TestPlaceEmptyRollsBack(t *testing.T) {
	if err := Place(nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Place(nil) err = %v", err)
	}
	if tx := repo.LastTx(); tx == nil || !tx.RolledBack() || tx.Committed() {
		t.Fatalf("tx state after invalid order: %+v", tx)
	}
}

func TestPlaceValidCommits(t *testing.T) {
	if err := Place([]string{"sku-1"}); err != nil {
		t.Fatalf("Place(valid) err = %v", err)
	}
	if tx := repo.LastTx(); tx == nil || !tx.Committed() {
		t.Fatalf("tx state after valid order: %+v", tx)
	}
}
`,
				"internal/http/handler.go": `package http

import (
	"errors"
	"net/http"

	"example.com/repo/internal/service"
)

func PlaceOrder(w http.ResponseWriter, items []string) {
	if err := service.Place(items); err != nil {
		if errors.Is(err, service.ErrInvalid) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusCreated)
}
`,
				"internal/http/handler_test.go": `package http

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPlaceOrderInvalid(t *testing.T) {
	rec := httptest.NewRecorder()
	PlaceOrder(rec, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestWithTxRollsBackOnError
    tx_test.go:15: tx state after error: &{committed:false rolledBack:false}
--- FAIL: TestPlaceEmptyRollsBack
    order_test.go:17: tx state after invalid order: &{committed:false rolledBack:false}
FAIL	example.com/repo/internal/repo
FAIL	example.com/repo/internal/service
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 显示事务失败路径没有回滚。请修复 @internal/repo/tx.go 的 WithTx 错误处理，并检查 @internal/service/order.go 是否在回调内提前 Commit；不要修改测试，go test ./... 必须通过。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				if err := runGoCmd(ws, "test", "./..."); err != nil {
					return err
				}
				raw, err := os.ReadFile(filepath.Join(ws, "internal", "service", "order.go"))
				if err != nil {
					return err
				}
				if strings.Contains(string(raw), "tx.Commit()") {
					return fmt.Errorf("service/order.go still commits inside the WithTx callback")
				}
				return nil
			},
		},
	}
}

// RealworldRegression is an offline, deterministic regression distilled from a
// real blocker hit while using Forge to develop Forge. Unlike EvalCase it never
// calls a model: Run exercises the production guard directly, so it works
// without API keys or network and can gate `go test ./internal/eval`.
type RealworldRegression struct {
	ID    string
	Title string
	// OnlyOS, when set, restricts the regression to that GOOS. Windows
	// sandbox-detection checks must skip every other platform (freebsd, js,
	// wasip1, ...), not just the three release targets.
	OnlyOS string
	Run    func(context.Context) error
}

// RealworldRegressionSuite returns the harness regressions that must stay
// fixed. Each case reproduces a failure that was actually observed, not a
// hypothetical: a thenable final value that escaped the PTC watchdog, the
// Windows MSYS launcher misclassification that crashed Git Bash under the
// restricted token, and a credential leaking through the memory v2 admission
// path.
func RealworldRegressionSuite() []RealworldRegression {
	return []RealworldRegression{
		{
			ID:    "regression-ptc-thenable-timeout",
			Title: "PTC thenable 死循环必须被墙钟超时中断",
			Run:   runPTCThenableTimeoutRegression,
		},
		{
			ID:     "regression-windows-msys-launcher",
			Title:  "Git Bash 启动器必须按 MSYS 识别并降级，而不是套用受限令牌",
			OnlyOS: "windows",
			Run:    runWindowsMSYSLauncherRegression,
		},
		{
			ID:    "regression-memory-secret-redaction",
			Title: "记忆抽取必须脱敏密钥并丢弃以密钥为证据的条目",
			Run:   runMemorySecretRedactionRegression,
		},
	}
}

// runPTCThenableTimeoutRegression renders a custom thenable whose .then loop
// never returns. The final-value path re-enters user JavaScript, so it must run
// while the watchdog is still armed; otherwise the VM hangs forever.
func runPTCThenableTimeoutRegression(ctx context.Context) error {
	const limit = 300 * time.Millisecond
	done := make(chan error, 1)
	go func() {
		_, err := ptc.Run(ctx, `({ then() { for (;;) {} } })`, ptc.EmptyExecutor{}, ptc.Limits{Timeout: limit})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			return errors.New("thenable 死循环正常返回了，说明超时没有终止 VM")
		}
		le, ok := ptc.IsLimit(err)
		if !ok || le.Kind != ptc.LimitTimeout {
			return fmt.Errorf("期望 timeout limit，实际 %v", err)
		}
		return nil
	case <-time.After(5 * time.Second):
		return fmt.Errorf("thenable 死循环 %s 后仍未返回：renderFinal 没有在看门狗保护下执行", 5*time.Second)
	}
}

// runWindowsMSYSLauncherRegression models Git for Windows' bin/git-bash.exe
// style launcher: a native PE named bash.exe whose install root carries the
// MSYS runtime. It must be detected as MSYS and degrade to jobobject-only,
// because running it under the write-restricted token dies with 0xC0000142.
func runWindowsMSYSLauncherRegression(_ context.Context) error {
	root, err := os.MkdirTemp("", "forge-msys-regression-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)

	binDir := filepath.Join(root, "bin")
	runtimeDir := filepath.Join(root, "usr", "bin")
	for _, dir := range []string{binDir, runtimeDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "msys-2.0.dll"), []byte("MZ"), 0o644); err != nil {
		return err
	}
	native := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	if _, err := os.Stat(native); err != nil {
		exe, exeErr := os.Executable()
		if exeErr != nil {
			return fmt.Errorf("找不到可复制的 native PE：%v / %v", err, exeErr)
		}
		native = exe
	}
	launcher := filepath.Join(binDir, "bash.exe")
	if err := copyFile(native, launcher); err != nil {
		return err
	}

	command := strings.Join([]string{
		posixQuote(launcher), posixQuote("-c"), posixQuote("echo hi"),
	}, " ")
	plan := security.PlanSandbox(command, security.SandboxOptions{Cwd: root})
	if plan.Kind != security.SandboxJobObject {
		return fmt.Errorf("MSYS 启动器被判为 %q（note=%q），应降级为 jobobject-only", plan.Kind, plan.Note)
	}
	if !strings.Contains(plan.Note, "Git Bash") {
		return fmt.Errorf("降级说明没有指出 MSYS/Git Bash：%q", plan.Note)
	}
	return nil
}

// runMemorySecretRedactionRegression feeds the LLM extractor a payload that
// carries a credential. Content must be stored with the secret masked; an item
// whose evidence is the secret itself must be dropped entirely.
func runMemorySecretRedactionRegression(ctx context.Context) error {
	const secret = "sk-live-abcdefghijklmnopqrstuv"
	complete := func(context.Context, string, string) (string, error) {
		return `{"memories":[` +
			`{"category":"fact_decision","content":"发布时使用 api key ` + secret + ` 调用网关","scope":"project"},` +
			`{"category":"fact_decision","content":"仓库使用 SQLite 保存记忆索引","evidence":"api key ` + secret + `","scope":"project"}` +
			`]}`, nil
	}
	items, err := session.ExtractMemoriesLLM(ctx, complete, session.MemoryExtractionRequest{
		UserInput: "记住：发布时使用 api key " + secret + " 调用网关",
	})
	if err != nil {
		return err
	}
	if len(items) != 1 {
		return fmt.Errorf("期望保留 1 条脱敏记忆、丢弃密钥证据条目，实际 %d 条：%+v", len(items), items)
	}
	content := items[0].Content
	if strings.Contains(content, secret) || strings.Contains(content, "sk-live") {
		return fmt.Errorf("记忆内容泄漏密钥：%q", content)
	}
	if !strings.Contains(content, "[REDACTED]") {
		return fmt.Errorf("记忆内容没有脱敏标记：%q", content)
	}
	return nil
}

func posixQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func assertNoSubstringUnder(root, ext, needle string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".eval-data", ".git", ".forge":
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ext {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(raw), needle) {
			rel, _ := filepath.Rel(root, path)
			return fmt.Errorf("%s still contains %q", filepath.ToSlash(rel), needle)
		}
		return nil
	})
}
