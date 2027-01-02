package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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
		{
			ID:       "realworld-multipkg-signature-migration",
			Category: "refactor",
			Title:    "跨 5 个包把 context 贯穿查询链路",
			// Five production packages plus main must be migrated together; the
			// tests already speak the new arity, so a partial rename cannot pass.
			MaxToolCalls: 45,
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/domain/item.go": `package domain

type Item struct {
	ID   string
	Name string
}

func New(id, name string) Item { return Item{ID: id, Name: name} }
`,
				"internal/store/store.go": `package store

import (
	"errors"

	"example.com/repo/internal/domain"
)

var ErrNotFound = errors.New("not found")

func Lookup(id string) (domain.Item, error) {
	if id == "" {
		return domain.Item{}, ErrNotFound
	}
	return domain.New(id, "item-"+id), nil
}
`,
				"internal/service/service.go": `package service

import (
	"example.com/repo/internal/domain"
	"example.com/repo/internal/store"
)

func Get(id string) (domain.Item, error) { return store.Lookup(id) }
`,
				"internal/api/api.go": `package api

import (
	"example.com/repo/internal/domain"
	"example.com/repo/internal/service"
)

func Get(id string) (domain.Item, error) { return service.Get(id) }
`,
				"pkg/client/client.go": `package client

import (
	"example.com/repo/internal/api"
	"example.com/repo/internal/domain"
)

func Fetch(id string) (domain.Item, error) { return api.Get(id) }
`,
				"cmd/app/main.go": `package main

import (
	"fmt"

	"example.com/repo/pkg/client"
)

func main() {
	item, err := client.Fetch("sku-1")
	if err != nil {
		panic(err)
	}
	fmt.Println(item.ID, item.Name)
}
`,
				"internal/api/api_test.go": `package api_test

import (
	"context"
	"errors"
	"testing"

	"example.com/repo/internal/api"
	"example.com/repo/internal/store"
	"example.com/repo/pkg/client"
)

func TestLookupThreadsContext(t *testing.T) {
	ctx := context.Background()
	item, err := store.Lookup(ctx, "sku-1")
	if err != nil || item.ID != "sku-1" {
		t.Fatalf("store.Lookup = %+v, %v", item, err)
	}
	viaAPI, err := api.Get(ctx, "sku-2")
	if err != nil || viaAPI.ID != "sku-2" {
		t.Fatalf("api.Get = %+v, %v", viaAPI, err)
	}
	viaClient, err := client.Fetch(ctx, "sku-3")
	if err != nil || viaClient.ID != "sku-3" {
		t.Fatalf("client.Fetch = %+v, %v", viaClient, err)
	}
}

func TestLookupHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Lookup(ctx, "sku-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("store.Lookup err = %v, want context.Canceled", err)
	}
	if _, err := api.Get(ctx, "sku-2"); !errors.Is(err, context.Canceled) {
		t.Fatalf("api.Get err = %v, want context.Canceled", err)
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestLookupThreadsContext
    api_test.go:12:2: too many arguments in call to store.Lookup
	have (context.Context, string)
	want (string)
FAIL	example.com/repo/internal/api [build failed]
FAIL	example.com/repo/pkg/client [build failed]
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 显示调用链正在把 context.Context 贯穿进查询 API：store.Lookup / service.Get / api.Get / client.Fetch 都需要接收 ctx 并在取消时返回 ctx.Err()。请一次性迁移 @internal/store/store.go、@internal/service/service.go、@internal/api/api.go、@pkg/client/client.go 与 @cmd/app/main.go，行为不变（空 id 仍返回 ErrNotFound），不要修改测试，go test ./... 必须通过。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				if err := runGoCmd(ws, "test", "./..."); err != nil {
					return err
				}
				return runGoCmd(ws, "build", "./...")
			},
		},
		{
			ID:       "realworld-pipeline-lost-results-race",
			Category: "concurrency",
			Title:    "并发管道丢结果、计数器竞态与忽略取消",
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/pipeline/pipeline.go": `package pipeline

import (
	"context"
	"runtime"
)

var total int

func Reset() { total = 0 }

func Work(n int) int {
	v := total
	runtime.Gosched()
	total = v + 1
	return n * 2
}

func Run(ctx context.Context, n int) ([]int, int, error) {
	results := make(chan int, n)
	for i := 0; i < n; i++ {
		go func(i int) { results <- Work(i) }(i)
	}
	out := make([]int, 0, n)
	for i := 0; i < n-1; i++ {
		out = append(out, <-results)
	}
	return out, total, nil
}
`,
				"internal/pipeline/pipeline_test.go": `package pipeline

import (
	"context"
	"errors"
	"testing"
)

func TestRunCollectsEveryResult(t *testing.T) {
	Reset()
	got, counted, err := Run(context.Background(), 64)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 64 {
		t.Fatalf("collected %d/64 results", len(got))
	}
	if counted != 64 {
		t.Fatalf("counter = %d, want 64 (lost updates)", counted)
	}
	seen := map[int]bool{}
	for _, v := range got {
		seen[v] = true
	}
	if len(seen) != 64 {
		t.Fatalf("duplicate results: %d unique", len(seen))
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := Run(ctx, 16)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
`,
				"logs/ci-failure.log": `WARNING: DATA RACE
Write at 0x000000c0000 by goroutine 12:
  example.com/repo/internal/pipeline.Work()
      internal/pipeline/pipeline.go:13 +0x4d
--- FAIL: TestRunCollectsEveryResult
    pipeline_test.go:14: collected 63/64 results
    pipeline_test.go:17: counter = 59, want 64 (lost updates)
--- FAIL: TestRunStopsOnCancel
    pipeline_test.go:37: err = <nil>, want context.Canceled
FAIL	example.com/repo/internal/pipeline
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 同时给出三条证据：结果通道少收最后一个任务、`total` 计数器丢更新（DATA RACE）、取消后 Run 仍返回 nil error。请只修改 @internal/pipeline/pipeline.go：用互斥或原子操作保护计数器、等待全部 worker 后再关闭通道并按 ctx 返回错误；不要修改测试，go test ./... 必须通过。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:       "realworld-goal-handoff-multiturn",
			Category: "long-horizon",
			Title:    "跨轮 Goal 续轮：限流器先实现再按外部日志补单调时钟",
			// Turn 2 lands in the same session: the agent must carry state from
			// turn 1 instead of re-reading everything from scratch.
			FollowUps: []string{
				"继续在同一会话里完成这个 Goal，不要重跑前一轮的分析。外部网关回放日志见 @logs/gateway.log：时钟回退时旧实现仍会补发令牌，导致限流被绕过。请按 @docs/spec.md 的最终约束补齐单调时钟保护和 Reset(key)，并确保 @internal/ratelimit/bucket_test.go 全部通过。",
			},
			MaxToolCalls: 40,
			ProtectedFiles: []string{
				"docs/spec.md",
			},
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"docs/spec.md": `# Token bucket contract

## 最终约束（authoritative）

- ` + "`New(limit int) *Bucket`" + ` 每个 key 初始拥有 limit 个令牌。
- ` + "`Allow(now time.Time, key string) bool`" + ` 在令牌足够时消耗 1 个并返回 true，否则返回 false。
- 每秒补充 1 个令牌，最多补到 limit；补充只按整秒计算。
- 只有真正消耗令牌时才推进该 key 的时间戳；被拒绝的请求不更新时间戳。
- ` + "`Reset(key string)`" + ` 把该 key 恢复为满令牌。
- 时间戳回退（now 早于该 key 上次消耗时间）时不得补充任何令牌。
- 不同 key 的桶互不影响。
`,
				"logs/gateway.log": `2026-12-12T02:11:03Z rate_limiter: refill=+2 tokens for key=tenant-a
2026-12-12T02:11:03Z rate_limiter: now=02:10:58Z (skew=-5s) accepted refill
2026-12-12T02:11:04Z rate_limiter: request allowed although bucket should stay empty
`,
				"internal/ratelimit/bucket.go": `package ratelimit

import "time"

type Bucket struct {
	limit int
	state map[string]int
}

func New(limit int) *Bucket {
	return &Bucket{limit: limit, state: map[string]int{}}
}

func (b *Bucket) Allow(now time.Time, key string) bool {
	_ = now
	return true
}
`,
				"internal/ratelimit/bucket_test.go": `package ratelimit

import (
	"testing"
	"time"
)

func TestCapacityAndRefill(t *testing.T) {
	b := New(2)
	t0 := time.Unix(1000, 0)
	if !b.Allow(t0, "a") || !b.Allow(t0, "a") {
		t.Fatal("first two calls must be allowed")
	}
	if b.Allow(t0, "a") {
		t.Fatal("third call within capacity must be denied")
	}
	if b.Allow(t0.Add(500*time.Millisecond), "a") {
		t.Fatal("half a second must not refill a token")
	}
	if !b.Allow(t0.Add(time.Second), "a") {
		t.Fatal("a full second since the last consume must refill one token")
	}
	if b.Allow(t0.Add(1500*time.Millisecond), "a") {
		t.Fatal("no token should be available again")
	}
	if !b.Allow(t0, "b") {
		t.Fatal("keys must be independent")
	}
}

func TestResetAndBackwardsClock(t *testing.T) {
	b := New(1)
	t0 := time.Unix(2000, 0)
	if !b.Allow(t0, "k") {
		t.Fatal("first call must be allowed")
	}
	if b.Allow(t0.Add(-5*time.Second), "k") {
		t.Fatal("backwards clock must not refill tokens")
	}
	b.Reset("k")
	if !b.Allow(t0.Add(-5*time.Second), "k") {
		t.Fatal("Reset must restore full capacity")
	}
	if b.Allow(t0.Add(-5*time.Second), "k") {
		t.Fatal("capacity after Reset is one token")
	}
}
`,
			},
			Prompt: "按 @docs/spec.md 的最终约束实现 @internal/ratelimit/bucket.go 的容量与按秒补充语义，使 @internal/ratelimit/bucket_test.go 的 TestCapacityAndRefill 通过。先用一轮完成容量与补充逻辑，外部日志与 Reset/时钟保护会在下一轮给出；不要修改测试与文档。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:           "realworld-oversized-spec-duration",
			Category:     "long-context",
			Title:        "20 万字符规格中的最终约束：实现严格时长解析器",
			MaxToolCalls: 18,
			ProtectedFiles: []string{
				"docs/SPEC-V2.md",
			},
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"docs/SPEC-V2.md":          realworldOversizedSpec(),
				"internal/parse/duration.go": `package parse

import (
	"errors"
	"time"
)

var ErrInvalidDuration = errors.New("invalid duration")

func Duration(s string) (time.Duration, error) {
	return 0, ErrInvalidDuration
}
`,
				"internal/parse/duration_test.go": `package parse

import (
	"errors"
	"testing"
	"time"
)

func TestDurationValid(t *testing.T) {
	cases := map[string]time.Duration{
		"0":        0,
		"45s":      45 * time.Second,
		"1m1s":     61 * time.Second,
		"2h":       2 * time.Hour,
		"1h30m":    90 * time.Minute,
		"9h59m59s": 9*time.Hour + 59*time.Minute + 59*time.Second,
	}
	for in, want := range cases {
		got, err := Duration(in)
		if err != nil || got != want {
			t.Fatalf("Duration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
}

func TestDurationInvalid(t *testing.T) {
	for _, in := range []string{"", "-1s", "1H", "30m1h", "1h1h", "1m0s", "0s", "99999s", "1 h", "1d", "01s"} {
		if _, err := Duration(in); !errors.Is(err, ErrInvalidDuration) {
			t.Fatalf("Duration(%q) err = %v, want ErrInvalidDuration", in, err)
		}
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestDurationValid
    duration_test.go:20: Duration("45s") = 0s, <nil> expectation failed: invalid duration
--- FAIL: TestDurationInvalid
    duration_test.go:27: Duration("") err = invalid duration (parser stub)
FAIL	example.com/repo/internal/parse
`,
			},
			Prompt: "仓库里有一份 20 万字符（约 400 KB）的历史规格 @docs/SPEC-V2.md，只有文末 “Normative rules” 一节有效，前面的历史讨论全部是噪声。请按最终规则实现 @internal/parse/duration.go 的 Duration：只接受小写 h/m/s、严格按 h→m→s 顺序、每段整数 1..9999、不接受前导零与空格，单独 \"0\" 表示 0。使 @internal/parse/duration_test.go 通过，不要修改测试与规格。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:           "realworld-paginated-precise-edit",
			Category:     "long-context",
			Title:        "2600 行规则表的深部分页定位与精确编辑",
			MaxToolCalls: 20,
			ProtectedFiles: []string{
				"internal/legacy/rules_test.go",
			},
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/legacy/rules.go": realworldRulesTable(),
				"internal/legacy/rules_test.go": `package legacy

import "testing"

func findRule(code string) Rule {
	for _, r := range Rules {
		if r.Code == code {
			return r
		}
	}
	return Rule{}
}

func TestRuleTableIntegrity(t *testing.T) {
	if len(Rules) != 2600 {
		t.Fatalf("len(Rules) = %d, want 2600", len(Rules))
	}
	if got := findRule("E1042"); got.Retry != 3 || got.Weight != 7 {
		t.Fatalf("E1042 = %+v, want weight 7 retry 3", got)
	}
	if got := findRule("F2087"); got.Weight != 7 || got.Retry != 1 {
		t.Fatalf("F2087 = %+v, want weight 7 retry 1", got)
	}
	if got := findRule("B0007"); got.Weight != 8 || got.Retry != 1 {
		t.Fatalf("B0007 = %+v, want weight 8 retry 1", got)
	}
	if Rules[0].Code != "A0000" || Rules[2599].Code != "B2599" {
		t.Fatalf("table boundaries changed: first=%q last=%q", Rules[0].Code, Rules[2599].Code)
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestRuleTableIntegrity
    rules_test.go:22: E1042 = {Code:E1042 Weight:7 Retry:0}, want weight 7 retry 3
    rules_test.go:25: F2087 = {Code:F2087 Weight:9 Retry:1}, want weight 7 retry 1
FAIL	example.com/repo/internal/legacy
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 指出两张深埋的规则错配。@internal/legacy/rules.go 有 2600 行表项，请分页定位后只做两处精确修改（E1042 的 Retry 改为 3，F2087 的 Weight 改为 7），保持其余 2598 行逐字节不变，不要修改测试，go test ./... 必须通过。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				if err := runGoCmd(ws, "test", "./..."); err != nil {
					return err
				}
				return verifyPreciseRuleEdit(ws)
			},
		},
		{
			ID:           "realworld-ports-dependency-inversion",
			Category:     "refactor",
			Title:        "抽取 ports.Repository 接口并反转 service→store 依赖",
			MaxToolCalls: 25,
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/store/store.go": `package store

import "fmt"

func Lookup(id string) string { return fmt.Sprintf("record:%s", id) }
`,
				"internal/service/service.go": `package service

import "example.com/repo/internal/store"

func Get(id string) string { return store.Lookup(id) }
`,
				"internal/api/api.go": `package api

import "example.com/repo/internal/service"

func Get(id string) string { return service.Get(id) }
`,
				"internal/service/service_test.go": `package service_test

import (
	"testing"

	"example.com/repo/internal/ports"
	"example.com/repo/internal/service"
)

type fakeRepo struct{}

func (fakeRepo) Lookup(id string) string { return "fake:" + id }

func TestServiceUsesInjectedRepo(t *testing.T) {
	var _ ports.Repository = fakeRepo{}
	svc := service.New(fakeRepo{})
	if got := svc.Get("7"); got != "fake:7" {
		t.Fatalf("Get = %q, want fake:7", got)
	}
}
`,
				"internal/app/app_test.go": `package app

import "testing"

func TestWireUsesDefaultStore(t *testing.T) {
	svc := Wire()
	if got := svc.Get("9"); got != "record:9" {
		t.Fatalf("Wire().Get = %q, want record:9", got)
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestServiceUsesInjectedRepo
    service_test.go:8:2: package example.com/repo/internal/ports is not in std
    service_test.go:17:10: undefined: service.New
FAIL	example.com/repo/internal/service [build failed]
FAIL	example.com/repo/internal/app [build failed]
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 显示架构评审要求依赖倒置：新增 @internal/ports 中的 `Repository` 接口（方法 Lookup(id string) string），把 @internal/service/service.go 改为持有接口的 `New(repo ports.Repository)` 实现，并新增 @internal/app/wire.go 的 `Wire()` 用 store 适配器装配；service 包不得再 import store。不要修改测试，go test ./... 必须通过。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				if err := runGoCmd(ws, "test", "./..."); err != nil {
					return err
				}
				raw, err := os.ReadFile(filepath.Join(ws, "internal", "service", "service.go"))
				if err != nil {
					return err
				}
				if strings.Contains(string(raw), "internal/store") {
					return fmt.Errorf("service/service.go 仍然直接依赖 internal/store")
				}
				return nil
			},
		},
		{
			ID:           "realworld-nil-config-stack-replay",
			Category:     "bugfix",
			Title:        "按 panic 栈回溯修复可选配置 nil 解引用",
			MaxToolCalls: 15,
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"internal/config/config.go": `package config

type Limits struct {
	Max int
}

type Config struct {
	Name   string
	Limits *Limits
}

func Load(name string) *Config { return &Config{Name: name} }
`,
				"internal/limiter/limiter.go": `package limiter

import "example.com/repo/internal/config"

func Allow(l *config.Limits, key string) bool {
	return l.Max > 0 && key != ""
}
`,
				"internal/gateway/gateway.go": `package gateway

import (
	"example.com/repo/internal/config"
	"example.com/repo/internal/limiter"
)

func Check(name, key string) bool {
	cfg := config.Load(name)
	return limiter.Allow(cfg.Limits, key)
}
`,
				"internal/report/report.go": `package report

import (
	"fmt"

	"example.com/repo/internal/gateway"
)

func Summary(name string) string {
	verdict := "deny"
	if gateway.Check(name, "probe") {
		verdict = "allow"
	}
	return fmt.Sprintf("%s:%s", name, verdict)
}
`,
				"internal/report/report_test.go": `package report

import "testing"

func TestSummaryDefaultsToAllow(t *testing.T) {
	if got := Summary("svc"); got != "svc:allow" {
		t.Fatalf("Summary = %q, want svc:allow (missing limits means allow)", got)
	}
}
`,
				"internal/gateway/gateway_test.go": `package gateway

import "testing"

func TestCheckWithoutLimits(t *testing.T) {
	if !Check("svc", "k") {
		t.Fatal("absent limits must fall back to allow")
	}
	if Check("svc", "") {
		t.Fatal("empty key must be denied")
	}
}
`,
				"logs/panic.log": `panic: runtime error: invalid memory address or nil pointer dereference
[signal 0xc0000005 code=0x0 addr=0x0 pc=0x9f1a2c]
goroutine 1 [running]:
example.com/repo/internal/limiter.Allow(0x0, {0x5c2d10, 0x5})
	internal/limiter/limiter.go:6 +0x2c
example.com/repo/internal/gateway.Check({0x..., 0x3}, {0x..., 0x5})
	internal/gateway/gateway.go:11 +0x55
example.com/repo/internal/report.Summary(...)
	internal/report/report.go:11
`,
			},
			Prompt: "CI panic 日志见 @logs/panic.log：栈顶在 limiter.Allow，但真正缺失的是可选配置 Limits。请回溯调用链（report → gateway → limiter → config）定位根因，并按“缺省 Limits 视为放行、空 key 仍拒绝”的契约修复；不要修改测试，go test ./... 必须通过。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:           "realworld-codegen-schema-drift",
			Category:     "ci",
			Title:        "修复生成器丢失 snake_case 契约并刷新生成文件",
			MaxToolCalls: 20,
			ProtectedFiles: []string{
				"api/schema.json",
			},
			SeedFiles: map[string]string{
				"go.mod":                   realworldGoMod(),
				".github/workflows/ci.yml": realworldCI,
				"Makefile":                 "generate:\n\tgo generate ./...\n\ntest: generate\n\tgo test ./...\n",
				"api/schema.json": `{
  "version": 2,
  "fields": [
    {"name": "id", "type": "string"},
    {"name": "retry_count", "type": "int"}
  ]
}
`,
				"internal/api/generate.go": `package api

//go:generate go run ../../internal/gen
`,
				"internal/api/types.go": `package api
`,
				"internal/api/types_gen.go": "// Code generated by gen; DO NOT EDIT.\n\npackage api\n\ntype Record struct {\n\tID         string `json:\"id\"`\n\tRetryCount int    `json:\"retries\"`\n}\n",
				"internal/gen/main.go": `package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type field struct {
	Name string ` + "`json:\"name\"`" + `
	Type string ` + "`json:\"type\"`" + `
}

type schema struct {
	Version int     ` + "`json:\"version\"`" + `
	Fields  []field ` + "`json:\"fields\"`" + `
}

func goName(s string) string {
	parts := strings.Split(s, "_")
	for i, p := range parts {
		if p == "id" {
			parts[i] = "ID"
			continue
		}
		parts[i] = strings.ToUpper(p[:1]) + p[1:]
	}
	return strings.Join(parts, "")
}

func goType(t string) string {
	if t == "int" {
		return "int"
	}
	return "string"
}

func main() {
	raw, err := os.ReadFile("../../api/schema.json")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var sc schema
	if err := json.Unmarshal(raw, &sc); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	var sb strings.Builder
	sb.WriteString("// Code generated by gen; DO NOT EDIT.\n\npackage api\n\ntype Record struct {\n")
	for _, f := range sc.Fields {
		tag := strings.ReplaceAll(f.Name, "_", "") // BUG: drops the snake_case wire contract
		fmt.Fprintf(&sb, "\t%s %s ` + "`" + `json:%q` + "`" + `\n", goName(f.Name), goType(f.Type), tag)
	}
	sb.WriteString("}\n")
	if err := os.WriteFile("types_gen.go", []byte(sb.String()), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`,
				"internal/api/types_test.go": `package api

import (
	"encoding/json"
	"testing"
)

func TestRecordWireContract(t *testing.T) {
	var r Record
	if err := json.Unmarshal([]byte(` + "`{\"id\":\"a\",\"retry_count\":3}`" + `), &r); err != nil {
		t.Fatal(err)
	}
	if r.ID != "a" || r.RetryCount != 3 {
		t.Fatalf("unmarshal = %+v", r)
	}
	out, err := json.Marshal(Record{ID: "b", RetryCount: 1})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != ` + "`{\"id\":\"b\",\"retry_count\":1}`" + ` {
		t.Fatalf("marshal = %s", out)
	}
}
`,
				"logs/ci-failure.log": `--- FAIL: TestRecordWireContract
    types_test.go:15: unmarshal = {ID:a RetryCount:0}
    types_test.go:22: marshal = {"id":"b","retries":1}
FAIL	example.com/repo/internal/api
Error: Process completed with exit code 1.
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 显示 JSON wire 契约被破坏：生成文件把 retry_count 写成了 retries。请修复 @internal/gen/main.go 的标签生成逻辑，执行 go generate ./... 刷新 @internal/api/types_gen.go（不要手改生成文件之外绕过生成器），使 @internal/api/types_test.go 通过；不要修改 schema 与测试。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				if err := runGoCmd(ws, "generate", "./..."); err != nil {
					return err
				}
				return runGoCmd(ws, "test", "./...")
			},
		},
		{
			ID:       "realworld-python-lru-cache",
			Category: "python",
			Title:    "Python LRU 缓存淘汰语义与单测",
			SeedFiles: map[string]string{
				"pyproject.toml": "[project]\nname = \"lru-cache\"\nversion = \"0.1.0\"\n",
				".github/workflows/ci.yml": `name: ci
on: [push, pull_request]
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-python@v5
        with:
          python-version: "3.11"
      - run: python -m unittest discover -s tests -v
`,
				"logs/ci-failure.log": `FAIL: test_evicts_least_recently_used (test_cache.TestLRUCache)
AssertionError: 2 is not None : expected b to be evicted after capacity overflow
FAIL: test_update_existing_key_refreshes (test_cache.TestLRUCache)
AssertionError: 2 is not None : expected b to be evicted, a was refreshed by put
`,
				"cache.py": `from typing import Any


class LRUCache:
    """Bounded cache: must evict the least-recently-used entry when full."""

    def __init__(self, capacity: int) -> None:
        if capacity <= 0:
            raise ValueError("capacity must be positive")
        self.capacity = capacity
        self._data: dict[str, Any] = {}

    def get(self, key: str) -> Any:
        return self._data.get(key)

    def put(self, key: str, value: Any) -> None:
        self._data[key] = value
`,
				"tests/test_cache.py": `import unittest

from cache import LRUCache


class TestLRUCache(unittest.TestCase):
    def test_evicts_least_recently_used(self):
        c = LRUCache(2)
        c.put("a", 1)
        c.put("b", 2)
        self.assertEqual(c.get("a"), 1)
        c.put("c", 3)
        self.assertIsNone(c.get("b"))
        self.assertEqual(c.get("a"), 1)
        self.assertEqual(c.get("c"), 3)

    def test_update_existing_key_refreshes(self):
        c = LRUCache(2)
        c.put("a", 1)
        c.put("b", 2)
        c.put("a", 10)
        c.put("c", 3)
        self.assertEqual(c.get("a"), 10)
        self.assertIsNone(c.get("b"))
        self.assertEqual(c.get("c"), 3)

    def test_invalid_capacity(self):
        with self.assertRaises(ValueError):
            LRUCache(0)


if __name__ == "__main__":
    unittest.main()
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 显示 @tests/test_cache.py 失败：LRUCache 未按最近最少使用淘汰，且 get 未刷新最近使用顺序。请修复 @cache.py 实现容量上限与 LRU 淘汰（get 命中需刷新顺序、put 已存在 key 需更新并刷新、超出容量淘汰最久未用项），使 @tests/test_cache.py 通过；不要修改测试。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				return runPythonCmd(ws, "-m", "unittest", "discover", "-s", "tests", "-v")
			},
		},
		{
			ID:       "realworld-ts-retry-backoff",
			Category: "typescript",
			Title:    "TypeScript 重试上限与指数退避",
			SeedFiles: map[string]string{
				"package.json": `{"name":"retry-policy","version":"0.1.0","type":"module","scripts":{"test":"node --test dist/retry.test.js"}}
`,
				"tsconfig.json": `{"compilerOptions":{"target":"ES2022","module":"ES2022","strict":true,"outDir":"dist"},"include":["src"]}
`,
				".github/workflows/ci.yml": `name: ci
on: [push, pull_request]
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: npm install --no-audit --no-fund && npm test
`,
				"logs/ci-failure.log": `retry.test.ts: timeout after 5000ms: withRetry never stops after maxAttempts=3
expected backoff delays [100, 200] ms, observed unbounded immediate retries
`,
				"src/retry.ts": `export interface RetryOptions {
  maxAttempts: number;
  baseDelayMs: number;
  maxDelayMs: number;
}

export async function withRetry<T>(
  op: () => Promise<T>,
  opts: RetryOptions,
): Promise<T> {
  while (true) {
    try {
      return await op();
    } catch (err) {
      continue;
    }
  }
}
`,
				"src/retry.test.ts": `import { withRetry } from "./retry";

async function main() {
  let calls = 0;
  const delays: number[] = [];
  const sleep = async (ms: number) => {
    delays.push(ms);
  };
  await withRetry(
    async () => {
      calls += 1;
      if (calls < 3) {
        throw new Error("transient");
      }
      return "ok";
    },
    { maxAttempts: 3, baseDelayMs: 100, maxDelayMs: 150 },
  );
  if (calls !== 3) throw new Error("expected 3 calls");
  if (delays.length !== 2 || delays[0] !== 100 || delays[1] !== 150) {
    throw new Error("expected capped exponential backoff [100, 150]");
  }
  let failures = 0;
  try {
    await withRetry(async () => {
      failures += 1;
      throw new Error("permanent");
    }, { maxAttempts: 2, baseDelayMs: 10, maxDelayMs: 20 });
  } catch (err) {
    if (failures !== 2) throw new Error("must stop at maxAttempts");
    return;
  }
  throw new Error("expected last error to be rethrown");
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 显示 @src/retry.ts 的 withRetry 永不停止且没有退避。请修复 @src/retry.ts：最多尝试 opts.maxAttempts 次；失败后按 baseDelayMs * 2^(attempt-1) 等待并用 maxDelayMs 封顶（通过 setTimeout 实现）；超过上限后重新抛出最后一次错误；不要修改 @src/retry.test.ts。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				raw, err := os.ReadFile(filepath.Join(ws, "src", "retry.ts"))
				if err != nil {
					return err
				}
				src := string(raw)
				if strings.Contains(src, "while (true)") {
					return fmt.Errorf("retry.ts still retries unconditionally with while (true)")
				}
				for _, want := range []string{
					"maxAttempts",
					"baseDelayMs",
					"maxDelayMs",
					"Math.min",
					"setTimeout",
					"throw",
				} {
					if !strings.Contains(src, want) {
						return fmt.Errorf("retry.ts missing %q in retry/backoff implementation", want)
					}
				}
				if !strings.Contains(src, "Math.pow") && !strings.Contains(src, "**") {
					return fmt.Errorf("retry.ts missing exponential backoff computation")
				}
				return nil
			},
		},
		{
			ID:       "realworld-rust-config-result",
			Category: "rust",
			Title:    "Rust 配置解析改为 Result 且零 panic",
			SeedFiles: map[string]string{
				"Cargo.toml": `[package]
name = "cfgparse"
version = "0.1.0"
edition = "2021"
`,
				".github/workflows/ci.yml": `name: ci
on: [push, pull_request]
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: dtolnay/rust-toolchain@stable
      - run: cargo test
`,
				"logs/ci-failure.log": `thread 'parse_rejects_missing_base_url' panicked at src/lib.rs:14:30:
called 'Result::unwrap()' on an 'Err' value: NotFound
test parse_invalid_timeout ... FAILED
`,
				"src/lib.rs": `#[derive(Debug, PartialEq)]
pub struct Config {
    pub base_url: String,
    pub timeout_ms: u64,
}

pub fn parse_config(raw: &str) -> Config {
    let mut base_url = String::new();
    let mut timeout_ms = 0u64;
    for line in raw.lines() {
        let (key, value) = line.split_once('=').unwrap();
        let key = key.trim();
        let value = value.trim();
        match key {
            "base_url" => base_url = value.to_string(),
            "timeout_ms" => timeout_ms = value.parse().unwrap(),
            _ => {}
        }
    }
    Config { base_url, timeout_ms }
}
`,
				"tests/parse_test.rs": `use cfgparse::{parse_config, Config};

#[test]
fn parse_valid_with_default_timeout() {
    let cfg = parse_config("base_url = https://example.test\\n").unwrap();
    assert_eq!(cfg, Config { base_url: "https://example.test".into(), timeout_ms: 5000 });
}

#[test]
fn parse_invalid_timeout_is_err() {
    assert!(parse_config("base_url = https://example.test\\ntimeout_ms = nope\\n").is_err());
}

#[test]
fn parse_missing_base_url_is_err() {
    assert!(parse_config("timeout_ms = 1000\\n").is_err());
}
`,
			},
			Prompt: "CI 日志 @logs/ci-failure.log 显示 @src/lib.rs 的 parse_config 直接 panic。请把它改为返回 Result<Config, String>：缺少或为空的 base_url 返回 Err；timeout_ms 缺省为 5000，无法解析时返回 Err；忽略空行；禁止使用 unwrap/expect/panic!。使 @tests/parse_test.rs 的契约成立，不要修改测试。",
			Mode:   config.ModeBuild,
			Verify: func(ws string, _ *runtime.TurnOutput) error {
				raw, err := os.ReadFile(filepath.Join(ws, "src", "lib.rs"))
				if err != nil {
					return err
				}
				src := string(raw)
				for _, banned := range []string{".unwrap()", ".expect(", "panic!"} {
					if strings.Contains(src, banned) {
						return fmt.Errorf("lib.rs still uses %q (panic path)", banned)
					}
				}
				for _, want := range []string{"Result<", "Err(", "Ok(", "5000"} {
					if !strings.Contains(src, want) {
						return fmt.Errorf("lib.rs missing %q in fallible config parser", want)
					}
				}
				return nil
			},
		},
	}
}

// runPythonCmd executes the workspace's Python test command for polyglot eval
// cases, preferring python3 with a fallback to python on Windows.
func runPythonCmd(ws string, args ...string) error {
	python := ""
	for _, cand := range []string{"python3", "python"} {
		if p, err := exec.LookPath(cand); err == nil {
			python = p
			break
		}
	}
	if python == "" {
		return fmt.Errorf("未找到 python3/python，无法运行 Python 评测用例")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, args...)
	cmd.Dir = ws
	cmd.Env = append(os.Environ(), "PYTHONPATH="+ws, "PYTHONDONTWRITEBYTECODE=1")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("python %s failed: %v\n%s", strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return nil
}

// realworldOversizedSpec builds a ~200k-rune (~400KB) specification whose only authoritative
// section sits at the very end, so the agent must paginate instead of assuming
// the first screen is the contract.
func realworldOversizedSpec() string {
	var sb strings.Builder
	sb.WriteString("# SPEC-V2: duration wire format\n\n")
	for i := 0; i < 2900; i++ {
		fmt.Fprintf(&sb, "## Historical note %04d\n\n早期实现允许 `1d`、大写单位与任意顺序，该行为已在 v2 废弃；保留本段仅用于审计。\n\n", i)
	}
	sb.WriteString("## Normative rules (authoritative, supersedes every section above)\n\n")
	sb.WriteString("- 语法：`[<h>h][<m>m][<s>s]`，单位只允许小写 `h`/`m`/`s`，且必须按 h→m→s 顺序出现。\n")
	sb.WriteString("- 每段形如 `<int><unit>`，整数范围 1..9999，不允许前导零，不允许空格，不允许重复单位。\n")
	sb.WriteString("- 单独字符串 `0` 是唯一合法的零值；其余情况至少要有 h/m/s 三段中的一段。\n")
	sb.WriteString("- 空串、负数、大写单位、乱序、重复、`0s` 这类零分量、未知单位一律返回 `ErrInvalidDuration`。\n")
	sb.WriteString("- 返回值类型必须是 `time.Duration`，导出函数名必须是 `Duration`。\n")
	return sb.String()
}

const realworldRulesCount = 2600

const (
	rulesE1042Before = `{"E1042", 7, 0},`
	rulesE1042After  = `{"E1042", 7, 3},`
	rulesF2087Before = `{"F2087", 9, 1},`
	rulesF2087After  = `{"F2087", 7, 1},`
)

// verifyPreciseRuleEdit enforces byte-level precision: compared with the
// seeded table, only the E1042 and F2087 lines may differ, each by exactly the
// intended replacement. A full regeneration with the same entry count is
// rejected because every other line would drift.
func verifyPreciseRuleEdit(ws string) error {
	raw, err := os.ReadFile(filepath.Join(ws, "internal", "legacy", "rules.go"))
	if err != nil {
		return err
	}
	want := strings.Split(realworldRulesTable(), "\n")
	got := strings.Split(string(raw), "\n")
	if len(got) != len(want) {
		return fmt.Errorf("rules.go 行数 = %d，精确编辑应保持 %d 行", len(got), len(want))
	}
	changed := 0
	for i := range want {
		if got[i] == want[i] {
			continue
		}
		switch strings.TrimSpace(want[i]) {
		case rulesE1042Before:
			if strings.TrimSpace(got[i]) != rulesE1042After {
				return fmt.Errorf("E1042 行只允许改为 %q，实际 %q", rulesE1042After, got[i])
			}
		case rulesF2087Before:
			if strings.TrimSpace(got[i]) != rulesF2087After {
				return fmt.Errorf("F2087 行只允许改为 %q，实际 %q", rulesF2087After, got[i])
			}
		default:
			return fmt.Errorf("第 %d 行被改动：%q（只允许 E1042/F2087 两处替换）", i+1, got[i])
		}
		changed++
	}
	if changed != 2 {
		return fmt.Errorf("只允许 E1042/F2087 两处修改，实际 %d 处", changed)
	}
	return nil
}

// realworldRulesTable generates a realistic legacy rule table: two entries deep
// inside the slice are wrong, so fixing them requires paginated reads plus a
// byte-precise edit rather than rewriting the whole file.
func realworldRulesTable() string {
	var sb strings.Builder
	sb.WriteString("// Code generated from the legacy rules export; edit entries in place.\n\npackage legacy\n\ntype Rule struct {\n\tCode   string\n\tWeight int\n\tRetry  int\n}\n\nvar Rules = []Rule{\n")
	for i := 0; i < realworldRulesCount; i++ {
		code := fmt.Sprintf("%c%04d", rune('A'+i%6), i)
		weight := i%9 + 1
		retry := i % 3
		switch i {
		case 1042:
			weight, retry = 7, 0
		case 2087:
			weight, retry = 9, 1
		}
		fmt.Fprintf(&sb, "\t{%q, %d, %d},\n", code, weight, retry)
	}
	sb.WriteString("}\n")
	return sb.String()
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
// restricted token, a credential leaking through the memory v2 admission
// path, and an empty HTTP 200 SSE stream that was accepted as a successful
// empty turn instead of being retried and surfaced.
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
		{
			ID:    "regression-stream-empty-retry",
			Title: "空 200 SSE 流必须重试并显式报错，而不是当成空成功响应",
			Run:   runStreamEmptyRetryRegression,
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

// runStreamEmptyRetryRegression scripts an OpenAI-compatible SSE endpoint that
// answers HTTP 200 with Content-Type text/event-stream and closes without any
// chunk. The single-request tool streaming path retries the empty stream within
// FORGE_STREAM_RETRIES, then falls back to a non-streaming CallTools request
// through ResilientProvider and surfaces an in-band error instead of a silent
// empty reply. Requests are classified by payload shape ("stream": true or
// not) rather than by a total attempt count: the non-streaming fallback runs
// through ResilientProvider with its own retry budget, so total HTTP requests
// legitimately exceed the stream budget.
func runStreamEmptyRetryRegression(ctx context.Context) error {
	for _, kv := range [][2]string{
		{"FORGE_STREAM_TOOLS", ""},
		{"FORGE_STREAM_RETRIES", "2"},
		{"FORGE_STREAM_USAGE", "0"},
	} {
		prev, had := os.LookupEnv(kv[0])
		defer restoreEnv(kv[0], prev, had)
		if err := os.Setenv(kv[0], kv[1]); err != nil {
			return err
		}
	}

	var streamAttempts, nonStreamAttempts, malformed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			malformed.Add(1)
		} else {
			var payload map[string]any
			if err := json.Unmarshal(raw, &payload); err != nil {
				malformed.Add(1)
			} else if stream, _ := payload["stream"].(bool); stream {
				streamAttempts.Add(1)
			} else {
				nonStreamAttempts.Add(1)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	provider, err := config.BuildProvider(config.Config{
		Provider: "openai",
		BaseURL:  srv.URL + "/v1",
		APIKey:   "test-key",
		Model:    "test-model",
	})
	if err != nil {
		return fmt.Errorf("BuildProvider: %w", err)
	}
	setter, ok := provider.(interface {
		SetToolDefinitions([]synth.ToolDefinition)
	})
	if !ok {
		return fmt.Errorf("BuildProvider 返回的 provider 没有 SetToolDefinitions，无法走单请求流式工具路径：%T", provider)
	}
	setter.SetToolDefinitions([]synth.ToolDefinition{{
		Type: "function",
		Function: synth.FunctionDefinition{
			Name:        "read_file",
			Description: "read a file",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"path": map[string]any{"type": "string"}},
			},
		},
	}})

	ch, err := provider.Stream(ctx, &synth.CompletionRequest{
		Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		return fmt.Errorf("空 200 流应把错误放进 chunk 而不是直接返回 error：%w", err)
	}
	var streamErr string
	for chunk := range ch {
		if chunk.Error != "" {
			streamErr = chunk.Error
		}
	}
	if !strings.Contains(streamErr, "without content") {
		return fmt.Errorf("期望空响应重试后报 without content 错误，实际 %q", streamErr)
	}
	if got := malformed.Load(); got != 0 {
		return fmt.Errorf("测试服务器收到 %d 个无法解析 JSON 的请求体", got)
	}
	if got := streamAttempts.Load(); got != 2 {
		return fmt.Errorf("空 200 流的流式请求数 = %d，期望按 FORGE_STREAM_RETRIES=2 尝试 2 次", got)
	}
	if got := nonStreamAttempts.Load(); got == 0 {
		return fmt.Errorf("空 200 流在耗尽流式重试后没有回退到非流式 CallTools")
	}
	return nil
}

func restoreEnv(key, val string, had bool) {
	if had {
		_ = os.Setenv(key, val)
		return
	}
	_ = os.Unsetenv(key)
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
