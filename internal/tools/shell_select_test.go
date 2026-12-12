package tools

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestCurrentShellRefreshesOnOverrideChange(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only shell selection test")
	}
	fakeBash := filepath.Join(t.TempDir(), "bash.exe")
	if err := os.WriteFile(fakeBash, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("FORGE_GIT_BASH", fakeBash)
	t.Setenv("FORGE_SHELL", "cmd")
	if got := currentShell(); got.Kind != "cmd" {
		t.Fatalf("currentShell kind = %q, want cmd", got.Kind)
	}

	// A changed override must not be masked by the process-wide cache.
	t.Setenv("FORGE_SHELL", "bash")
	if got := currentShell(); got.Kind != "bash" || got.Path != fakeBash {
		t.Fatalf("after FORGE_SHELL=bash got %+v, want bash at %s", got, fakeBash)
	}
}

func TestShellCommandBuildsInterpreterArgv(t *testing.T) {
	fakeBash := filepath.Join(t.TempDir(), "bash.exe")
	if err := os.WriteFile(fakeBash, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := shellSpec{Kind: "bash", Path: fakeBash, Args: []string{"-lc"}}

	cmd := shellCommand(context.Background(), spec, "echo hi")
	if cmd.Path != fakeBash {
		t.Fatalf("path = %q, want %q", cmd.Path, fakeBash)
	}
	wantArgs := []string{fakeBash, "-lc", "echo hi"}
	if !reflect.DeepEqual(cmd.Args, wantArgs) {
		t.Fatalf("args = %#v, want %#v", cmd.Args, wantArgs)
	}
}
