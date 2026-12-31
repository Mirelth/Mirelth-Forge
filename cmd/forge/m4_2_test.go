package main

import "testing"

func TestAutonomousFlagsParsing(t *testing.T) {
	opts, code, done := parseFlags([]string{"--autonomous", "--brief", "spec.md", "--autonomous-wall-seconds", "60", "run"})
	if done || code != 0 {
		t.Fatalf("done=%v code=%d", done, code)
	}
	if !opts.autonomous || opts.briefPath != "spec.md" || opts.autonomousWallSec != 60 || !cliHeadlessMode(opts) {
		t.Fatalf("opts = %+v", opts)
	}
	if _, code, done := parseFlags([]string{"--autonomous-wall-seconds", "0"}); !done || code == 0 {
		t.Fatalf("invalid wall seconds should fail: code=%d done=%v", code, done)
	}
}
