package main

import "testing"

func TestMaxCostUSDFlagParsing(t *testing.T) {
	opts, code, done := parseFlags([]string{"--max-cost-usd", "1.75", "run", "hi"})
	if done || code != 0 {
		t.Fatalf("parseFlags done=%v code=%d", done, code)
	}
	if opts.ov.MaxCostUSD != 1.75 {
		t.Fatalf("MaxCostUSD = %v, want 1.75", opts.ov.MaxCostUSD)
	}
	if _, code, done := parseFlags([]string{"--max-cost-usd", "-1"}); !done || code == 0 {
		t.Fatalf("negative budget should be rejected: code=%d done=%v", code, done)
	}
}
