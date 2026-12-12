package security

import (
	"runtime"
	"strings"
	"testing"
)

func TestSandboxPlanHasRealIsolation(t *testing.T) {
	cases := []struct {
		name string
		plan SandboxPlan
		want bool
	}{
		{"seatbelt", SandboxPlan{Kind: SandboxSeatbelt, File: "sandbox-exec"}, true},
		{"bubblewrap", SandboxPlan{Kind: SandboxBubblewrap, File: "bwrap"}, true},
		{"seatbelt without launcher", SandboxPlan{Kind: SandboxSeatbelt}, false},
		{"landlock probe", SandboxPlan{Kind: SandboxLandlock}, false},
		{"job object", SandboxPlan{Kind: SandboxJobObject}, false},
		{"unsupported", SandboxPlan{Kind: SandboxUnsupported}, false},
		{"unknown kind with file", SandboxPlan{Kind: SandboxKind("other"), File: "x"}, false},
	}
	for _, tc := range cases {
		if got := tc.plan.HasRealIsolation(); got != tc.want {
			t.Errorf("%s: HasRealIsolation()=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSandboxPlansRealLaunchers(t *testing.T) {
	opts := SandboxOptions{Cwd: t.TempDir(), Network: false}

	seatbelt := planSandboxForKind(SandboxSeatbelt, "echo hi", opts)
	if !seatbelt.HasRealIsolation() || seatbelt.File != "sandbox-exec" {
		t.Fatalf("seatbelt plan must launch sandbox-exec: %+v", seatbelt)
	}
	if !strings.Contains(seatbelt.Note, "网络=禁止") {
		t.Fatalf("seatbelt note must state the network policy: %q", seatbelt.Note)
	}

	bwrap := planSandboxForKind(SandboxBubblewrap, "echo hi", opts)
	if !bwrap.HasRealIsolation() || bwrap.File != "bwrap" {
		t.Fatalf("bubblewrap plan must launch bwrap: %+v", bwrap)
	}
	foundUnshare := false
	for _, a := range bwrap.Args {
		if a == "--unshare-net" {
			foundUnshare = true
		}
	}
	if !foundUnshare {
		t.Fatalf("bubblewrap plan without network must unshare net: %+v", bwrap.Args)
	}
}

func TestSandboxPlansWithoutIsolationAreHonest(t *testing.T) {
	opts := SandboxOptions{Cwd: t.TempDir()}
	cases := []struct {
		kind   SandboxKind
		marker string
	}{
		{SandboxLandlock, "无文件系统与网络隔离"},
		{SandboxJobObject, "无文件系统与网络隔离"},
		{SandboxUnsupported, "无文件系统与网络隔离"},
	}
	for _, tc := range cases {
		plan := planSandboxForKind(tc.kind, "echo hi", opts)
		if plan.Kind != tc.kind {
			t.Errorf("%s: kind=%s", tc.kind, plan.Kind)
		}
		if plan.File != "" || plan.HasRealIsolation() {
			t.Errorf("%s: must not claim a real sandbox: %+v", tc.kind, plan)
		}
		if !strings.Contains(plan.Note, tc.marker) {
			t.Errorf("%s: note must state the missing isolation: %q", tc.kind, plan.Note)
		}
		if strings.Contains(plan.Note, "OS 沙箱") {
			t.Errorf("%s: note must not present a hint as a sandbox: %q", tc.kind, plan.Note)
		}
	}
}

func TestDetectSandboxWindowsHasNoRealIsolation(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific detection")
	}
	plan := PlanSandbox("echo hi", SandboxOptions{Cwd: t.TempDir()})
	if plan.Kind != SandboxJobObject {
		t.Fatalf("kind=%s, want jobobject", plan.Kind)
	}
	if plan.HasRealIsolation() {
		t.Fatalf("job object must not claim real isolation: %+v", plan)
	}
}
