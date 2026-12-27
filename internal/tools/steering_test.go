package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestGuardedToolSteeringConsumptionModes(t *testing.T) {
	const steerMsg = "请改用 sync.RWMutex 实现"
	cases := []struct {
		name       string
		env        string
		setMode    bool
		owned      bool
		wantInject bool
	}{
		{name: "native_loop_owned_skips_tool_injection", env: "", setMode: true, owned: true, wantInject: false},
		{name: "legacy_fallback_injects_with_env_zero", env: "0", setMode: true, owned: false, wantInject: true},
		{name: "unconfigured_guard_keeps_legacy_compat", env: "", setMode: false, wantInject: true},
		{name: "env_explicit_native_skips_tool_injection", env: "1", setMode: false, wantInject: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FORGE_NATIVE_LOOP", tc.env)
			exec, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
			if tc.setMode {
				guard.SetLoopSteerOwned(tc.owned)
			}
			guard.PushSteer(steerMsg)
			if err := os.WriteFile(filepath.Join(cwd, "steer-mode.txt"), []byte("hello"), 0o644); err != nil {
				t.Fatal(err)
			}
			res := mustExec(t, exec, "read_file", map[string]any{"path": "steer-mode.txt"})
			if res.IsError {
				t.Fatalf("read_file failed: %+v", res)
			}
			injected := strings.Contains(res.Content, "<user-steering-instruction>") ||
				strings.Contains(res.Content, steerMsg)
			var drained []string
			for _, s := range guard.DrainSteer() {
				if s == steerMsg {
					drained = append(drained, s)
				}
			}
			if tc.wantInject {
				if !injected {
					t.Fatalf("expected legacy tool-result steering injection, got %q", res.Content)
				}
				if len(drained) != 0 {
					t.Fatalf("steering should be consumed from tool result, still queued: %v", drained)
				}
				return
			}
			if injected {
				t.Fatalf("native loop must not inject steering into tool result: %q", res.Content)
			}
			if len(drained) != 1 {
				t.Fatalf("steering should stay queued for the loop drain, got %v", drained)
			}
		})
	}
}
