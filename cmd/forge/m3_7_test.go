package main

import "testing"

func TestBestOfNFlagParsing(t *testing.T) {
	opts, code, done := parseFlags([]string{"--best-of-n", "3", "run", "hi"})
	if done || code != 0 {
		t.Fatalf("done=%v code=%d", done, code)
	}
	if opts.bestOfN != 3 || !opts.printMode || !cliHeadlessMode(opts) {
		t.Fatalf("opts = %+v", opts)
	}
	if _, code, done := parseFlags([]string{"--best-of-n", "9"}); !done || code == 0 {
		t.Fatalf("out-of-range should be rejected: code=%d done=%v", code, done)
	}
}
