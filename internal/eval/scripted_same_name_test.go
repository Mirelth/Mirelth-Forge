package eval

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// TestScriptedSameNameToolsKeepDistinctArguments locks the shared CallTools
// contract: a second call to the same tool name must carry its own arguments,
// both within one turn and across turns of the same session.
func TestScriptedSameNameToolsKeepDistinctArguments(t *testing.T) {
	for _, legacy := range []string{"", "0"} {
		t.Setenv("FORGE_NATIVE_LOOP", legacy)
		dir := t.TempDir()
		cfg := config.Load(config.Overrides{Provider: "demo", Model: "scripted-same-name", Cwd: dir, DataDir: t.TempDir(), Yes: true})
		eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{})
		if err != nil {
			t.Fatal(err)
		}
		eng.Provider = NewScriptedProvider(
			[]synth.FunctionCall{
				writeCall("w1", "a.txt", "AAA"),
				writeCall("w2", "b.txt", "BBB"),
			},
			[]synth.FunctionCall{
				writeCall("w3", "c.txt", "CCC"),
			},
		)
		if err := eng.RebuildAgent(); err != nil {
			eng.Close()
			t.Fatal(err)
		}
		ctx := context.Background()
		if _, err := eng.RunTurn(ctx, "write a and b", nil, nil, nil, nil); err != nil {
			eng.Close()
			t.Fatal(err)
		}
		if _, err := eng.RunTurn(ctx, "write c", nil, nil, nil, nil); err != nil {
			eng.Close()
			t.Fatal(err)
		}
		eng.Close()
		for name, want := range map[string]string{"a.txt": "AAA", "b.txt": "BBB", "c.txt": "CCC"} {
			raw, rerr := os.ReadFile(filepath.Join(dir, name))
			if rerr != nil || string(raw) != want {
				t.Fatalf("legacy=%q %s = %q (err=%v), want %q: same-name tool arguments reused", legacy, name, string(raw), rerr, want)
			}
		}
	}
}
