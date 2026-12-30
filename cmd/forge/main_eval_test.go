package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/eval"
)

func TestParseFlagsEvalRunsAndScripted(t *testing.T) {
	opts, code, done := parseFlags([]string{"--eval", "--eval-runs", "3", "--eval-scripted"})
	if done || code != 0 {
		t.Fatalf("parse failed: done=%v code=%d", done, code)
	}
	if !opts.evalMode || opts.evalRuns != 3 || !opts.evalScripted {
		t.Fatalf("unexpected options: %+v", opts)
	}

	opts, _, _ = parseFlags([]string{"--eval"})
	if opts.evalRuns != 1 || opts.evalScripted {
		t.Fatalf("defaults wrong: runs=%d scripted=%v", opts.evalRuns, opts.evalScripted)
	}

	opts, code, done = parseFlags([]string{"--eval-runs=5"})
	if done || code != 0 || opts.evalRuns != 5 {
		t.Fatalf("--eval-runs=5 parse failed: opts=%+v code=%d done=%v", opts, code, done)
	}

	opts, code, done = parseFlags([]string{"--eval", "--eval-trace-dir", "/tmp/traces"})
	if done || code != 0 || opts.evalTraceDir != "/tmp/traces" {
		t.Fatalf("--eval-trace-dir parse failed: opts=%+v code=%d done=%v", opts, code, done)
	}

	for _, bad := range []string{"0", "17", "abc"} {
		if _, code, done := parseFlags([]string{"--eval-runs", bad}); !done || code != 1 {
			t.Fatalf("--eval-runs %s should be rejected: code=%d done=%v", bad, code, done)
		}
	}
}

func writeReport(t *testing.T, path string, rep eval.SuiteReport) {
	t.Helper()
	raw, err := rep.MarshalJSONBytes()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunEvalCompareReportsRegression(t *testing.T) {
	dir := t.TempDir()
	base := eval.SuiteReport{
		SuiteName: "realworld", Provider: "demo", Model: "fake",
		Total: 2, Passed: 2, PassRate: 100, PassAt1: 100,
		Results: []eval.CaseResult{
			{ID: "case-a", Title: "a", Passed: true, PassAt1: true},
			{ID: "case-b", Title: "b", Passed: true, PassAt1: true},
		},
	}
	current := base
	current.Passed = 1
	current.PassRate = 50
	current.PassAt1 = 50
	current.Results = []eval.CaseResult{
		{ID: "case-a", Title: "a", Passed: true, PassAt1: true},
		{ID: "case-b", Title: "b", Passed: false},
	}
	basePath := filepath.Join(dir, "base.json")
	curPath := filepath.Join(dir, "current.json")
	writeReport(t, basePath, base)
	writeReport(t, curPath, current)

	if code := runEvalCompare(context.Background(), basePath, curPath, cliOptions{}); code == 0 {
		t.Fatalf("expected non-zero exit for a regression")
	}

	cleanPath := filepath.Join(dir, "clean.json")
	writeReport(t, cleanPath, base)
	if code := runEvalCompare(context.Background(), basePath, cleanPath, cliOptions{}); code != 0 {
		t.Fatalf("identical reports must compare cleanly, got code %d", code)
	}
}

func TestRunEvalCompareMissingFile(t *testing.T) {
	dir := t.TempDir()
	if code := runEvalCompare(context.Background(), filepath.Join(dir, "missing.json"), filepath.Join(dir, "also-missing.json"), cliOptions{}); code != 1 {
		t.Fatalf("missing baseline must exit 1, got %d", code)
	}
}
