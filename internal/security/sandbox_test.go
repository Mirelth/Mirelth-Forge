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
		{"restricted token is write-only", SandboxPlan{Kind: SandboxRestrictedToken, File: "forge.exe"}, false},
		{"seatbelt without launcher", SandboxPlan{Kind: SandboxSeatbelt}, false},
		{"landlock probe only", SandboxPlan{Kind: SandboxLandlock}, false},
		{"restricted token without wrapper", SandboxPlan{Kind: SandboxRestrictedToken}, false},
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

func TestSandboxPlanWriteIsolated(t *testing.T) {
	cases := []struct {
		plan SandboxPlan
		want bool
	}{
		{SandboxPlan{Kind: SandboxSeatbelt, File: "sandbox-exec"}, true},
		{SandboxPlan{Kind: SandboxBubblewrap, File: "bwrap"}, true},
		{SandboxPlan{Kind: SandboxLandlock, File: "forge"}, true},
		{SandboxPlan{Kind: SandboxRestrictedToken, File: "forge.exe"}, true},
		{SandboxPlan{Kind: SandboxRestrictedToken}, false},
		{SandboxPlan{Kind: SandboxJobObject}, false},
	}
	for _, tc := range cases {
		if got := tc.plan.WriteIsolated(); got != tc.want {
			t.Errorf("%s: WriteIsolated()=%v, want %v", tc.plan.Kind, got, tc.want)
		}
	}
}

func TestSandboxPlanLabel(t *testing.T) {
	cases := []struct {
		plan SandboxPlan
		want string
	}{
		{SandboxPlan{Kind: SandboxBubblewrap}, "bwrap+net-off"},
		{SandboxPlan{Kind: SandboxBubblewrap, Network: true}, "bwrap"},
		{SandboxPlan{Kind: SandboxLandlock}, "landlock"},
		{SandboxPlan{Kind: SandboxLandlock, Network: true}, "landlock"},
		{SandboxPlan{Kind: SandboxSeatbelt}, "seatbelt"},
		{SandboxPlan{Kind: SandboxRestrictedToken}, "restricted-token"},
		{SandboxPlan{Kind: SandboxJobObject}, "jobobject-only"},
		{SandboxPlan{Kind: SandboxUnsupported}, "unsupported"},
	}
	for _, tc := range cases {
		if got := tc.plan.Label(); got != tc.want {
			t.Errorf("%s: Label()=%q, want %q", tc.plan.Kind, got, tc.want)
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
	if bwrap.Label() != "bwrap+net-off" {
		t.Fatalf("bwrap net-off plan label=%q", bwrap.Label())
	}
}

func TestSandboxPlansWithoutIsolationAreHonest(t *testing.T) {
	opts := SandboxOptions{Cwd: t.TempDir()}
	for _, kind := range []SandboxKind{SandboxJobObject, SandboxUnsupported} {
		plan := planSandboxForKind(kind, "echo hi", opts)
		if plan.Kind != kind {
			t.Errorf("%s: kind=%s", kind, plan.Kind)
		}
		if plan.HasRealIsolation() || plan.WriteIsolated() {
			t.Fatalf("%s: must not claim isolation here: %+v", kind, plan)
		}
		if !strings.Contains(plan.Note, "无文件系统与网络隔离") {
			t.Errorf("%s: note must state the missing isolation: %q", kind, plan.Note)
		}
		if strings.Contains(plan.Note, "OS 沙箱") {
			t.Errorf("%s: note must not present a hint as a sandbox: %q", kind, plan.Note)
		}
	}
}

func TestSandboxPlatformLevelsAreHonest(t *testing.T) {
	opts := SandboxOptions{Cwd: t.TempDir()}
	// Landlock: Linux may return a wrapper plan, other platforms must say the
	// level is unavailable instead of claiming it.
	landlock := planSandboxForKind(SandboxLandlock, "echo hi", opts)
	if landlock.Kind != SandboxLandlock {
		t.Fatalf("landlock kind=%s", landlock.Kind)
	}
	if runtime.GOOS != "linux" {
		if landlock.WriteIsolated() || landlock.HasRealIsolation() {
			t.Fatalf("landlock must not claim isolation off Linux: %+v", landlock)
		}
		if !strings.Contains(landlock.Note, "无文件系统与网络隔离") {
			t.Fatalf("landlock stub note must be honest: %q", landlock.Note)
		}
	}
	// Windows write-restricted token: never a full isolation (network and reads
	// stay open), so run_code must keep asking for approval.
	restricted := planSandboxForKind(SandboxRestrictedToken, "echo hi", opts)
	if runtime.GOOS != "windows" {
		if restricted.WriteIsolated() || restricted.HasRealIsolation() {
			t.Fatalf("restricted token must not claim isolation off Windows: %+v", restricted)
		}
		if !strings.Contains(restricted.Note, "无文件系统与网络隔离") {
			t.Fatalf("restricted-token stub note must be honest: %q", restricted.Note)
		}
		return
	}
	if restricted.HasRealIsolation() {
		t.Fatalf("write-only isolation must not skip run_code approval: %+v", restricted)
	}
	if restricted.Kind != SandboxJobObject || restricted.File != "" {
		t.Fatalf("shell commands must degrade to jobobject-only on Windows: %+v", restricted)
	}
	if !strings.Contains(restricted.Note, "无文件系统与网络隔离") {
		t.Fatalf("degraded shell note must be honest: %q", restricted.Note)
	}
}

func TestSandboxStatusLabelMatchesDetection(t *testing.T) {
	label := SandboxStatusLabel()
	switch DetectSandbox() {
	case SandboxBubblewrap:
		if label != "bwrap+net-off" {
			t.Fatalf("label=%q, want bwrap+net-off", label)
		}
	case SandboxLandlock:
		// TCP-only mediation must never render as a network-off level.
		if label != "landlock" {
			t.Fatalf("label=%q, want landlock", label)
		}
	default:
		if label != string(DetectSandbox()) {
			t.Fatalf("label=%q, want %q", label, DetectSandbox())
		}
	}
}
