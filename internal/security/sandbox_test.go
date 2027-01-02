package security

import (
	"os"
	"path/filepath"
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
		{SandboxPlan{Kind: SandboxBubblewrap, Seccomp: true}, "bwrap+net-off+seccomp"},
		{SandboxPlan{Kind: SandboxLandlock}, "landlock"},
		{SandboxPlan{Kind: SandboxLandlock, Network: true}, "landlock"},
		{SandboxPlan{Kind: SandboxLandlock, Seccomp: true}, "landlock+seccomp"},
		{SandboxPlan{Kind: SandboxLandlock, EgressProxy: true}, "landlock+egress"},
		{SandboxPlan{Kind: SandboxLandlock, Seccomp: true, EgressProxy: true}, "landlock+seccomp+egress"},
		{SandboxPlan{Kind: SandboxSeatbelt}, "seatbelt+net-off"},
		{SandboxPlan{Kind: SandboxSeatbelt, Network: true}, "seatbelt"},
		{SandboxPlan{Kind: SandboxSeatbelt, Network: true, EgressProxy: true}, "seatbelt+egress"},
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
	if bwrap.Label() != "bwrap+net-off" && bwrap.Label() != "bwrap+net-off+seccomp" {
		t.Fatalf("bwrap net-off plan label=%q", bwrap.Label())
	}
	if bwrap.Seccomp {
		inner := strings.Join(bwrap.Args, " ")
		if !strings.Contains(inner, sandboxWrapperArg) {
			t.Fatalf("bwrap seccomp plan must route the inner command through the wrapper: %v", bwrap.Args)
		}
		sep := -1
		boundExe := false
		for i, a := range bwrap.Args {
			if a == "--" {
				sep = i
				break
			}
			if a == "--ro-bind" && i+2 < len(bwrap.Args) && bwrap.Args[i+1] == bwrap.Args[i+2] && bwrap.Args[i+1] != "/" {
				boundExe = true
			}
		}
		if sep < 0 || !boundExe {
			t.Fatalf("bwrap seccomp plan must --ro-bind the wrapper executable before --: %v", bwrap.Args)
		}
	}
}

func TestSeatbeltProfileResolvesWritableSymlinks(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	linkDir := filepath.Join(root, "link")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	profile := SeatbeltProfile(SandboxOptions{Cwd: linkDir})
	if !strings.Contains(profile, SeatbeltQuote(filepath.Clean(linkDir))) {
		t.Fatalf("SeatbeltProfile missing symlinked cwd %q:\n%s", linkDir, profile)
	}
	resolved, err := filepath.EvalSymlinks(linkDir)
	if err == nil && !strings.Contains(profile, SeatbeltQuote(filepath.Clean(resolved))) {
		t.Fatalf("SeatbeltProfile missing resolved cwd %q:\n%s", resolved, profile)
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
		want := "bwrap+net-off"
		if seccompFilterAvailable() {
			want = "bwrap+net-off+seccomp"
		}
		if label != want {
			t.Fatalf("label=%q, want %s", label, want)
		}
	case SandboxLandlock:
		// TCP-only mediation must never render as a network-off level, and the
		// badge must list the layers that really run.
		if !strings.HasPrefix(label, "landlock") {
			t.Fatalf("label=%q, want a landlock prefix", label)
		}
		if strings.Contains(label, "net-off") {
			t.Fatalf("label=%q must not claim a network-off level", label)
		}
		if seccompFilterAvailable() && !strings.Contains(label, "seccomp") {
			t.Fatalf("label=%q must list seccomp when the filter is available", label)
		}
	case SandboxAppContainer, SandboxRestrictedToken:
		// Windows levels must pair the host maximum with the shell degradation:
		// bash/bg commands are jobobject-only while run_code gets this level.
		want := string(DetectSandbox()) + windowsShellDegradedSuffix
		if label != want {
			t.Fatalf("label=%q, want %q", label, want)
		}
	default:
		if label != string(DetectSandbox()) {
			t.Fatalf("label=%q, want %q", label, DetectSandbox())
		}
	}
}

// seccompInput models struct seccomp_data for the filter simulator.
type seccompInput struct {
	arch uint32
	nr   uint32
	args [6]uint64
}

// runSeccompFilter interprets the instruction subset the deny list uses. It
// mirrors classic-BPF semantics: jump offsets count from the next instruction.
func runSeccompFilter(t *testing.T, program []seccompInstruction, in seccompInput) uint32 {
	t.Helper()
	var a uint32
	for pc := 0; pc < len(program); pc++ {
		ins := program[pc]
		switch ins.Code {
		case bpfLDWAbs:
			switch ins.K {
			case seccompDataArchOffset:
				a = in.arch
			case seccompDataNrOffset:
				a = in.nr
			case seccompDataArg0Offset:
				a = uint32(in.args[0])
			case seccompDataArg1Offset:
				a = uint32(in.args[1])
			default:
				t.Fatalf("unexpected load offset %d", ins.K)
			}
		case bpfJA:
			pc += int(ins.K)
		case bpfJEQ:
			if a == ins.K {
				pc += int(ins.Jt)
			} else {
				pc += int(ins.Jf)
			}
		case bpfJGE:
			if a >= ins.K {
				pc += int(ins.Jt)
			} else {
				pc += int(ins.Jf)
			}
		case bpfAND:
			a &= ins.K
		case bpfRET:
			return ins.K
		default:
			t.Fatalf("unexpected opcode %#x", ins.Code)
		}
	}
	t.Fatal("filter ran past its last instruction")
	return 0
}

func amd64SeccompSpec(denyUDP bool) seccompFilterSpec {
	return seccompFilterSpec{
		Arch:                 seccompAuditArchX86_64,
		DeniedSyscalls:       []uint32{101, 425, 426, 321},
		BlockDatagramSockets: denyUDP,
		SocketSyscall:        41,
	}
}

func TestSeccompFilterProgramStructure(t *testing.T) {
	program, err := buildSeccompFilter(amd64SeccompSpec(true))
	if err != nil {
		t.Fatal(err)
	}
	if len(program) == 0 || len(program) > seccompMaxProgram {
		t.Fatalf("instruction count=%d", len(program))
	}
	for i, ins := range program {
		if ins.Code != bpfJEQ && ins.Code != bpfJGE {
			continue
		}
		for _, off := range []uint8{ins.Jt, ins.Jf} {
			if i+1+int(off) >= len(program) {
				t.Fatalf("instruction %d jumps outside the program (offset %d, len %d)", i, off, len(program))
			}
		}
	}
	if program[len(program)-1].K != seccompRetErrno|seccompErrnoEPERM {
		t.Fatalf("last instruction must be the shared deny return: %+v", program[len(program)-1])
	}
	if program[len(program)-2].K != seccompRetAllow {
		t.Fatalf("fallthrough must allow: %+v", program[len(program)-2])
	}
	if _, err := buildSeccompFilter(seccompFilterSpec{Arch: 0x1234}); err == nil {
		t.Fatal("unknown audit architectures must be rejected")
	}
	if _, err := buildSeccompFilter(seccompFilterSpec{Arch: seccompAuditArchX86_64, BlockDatagramSockets: true}); err == nil {
		t.Fatal("datagram blocking without growth a socket number must fail")
	}
}

func TestSeccompFilterDeniesHighRiskSyscalls(t *testing.T) {
	program, err := buildSeccompFilter(amd64SeccompSpec(false))
	if err != nil {
		t.Fatal(err)
	}
	const errnoEPERM = seccompRetErrno | seccompErrnoEPERM
	for _, nr := range []uint32{101, 425, 426, 321} {
		got := runSeccompFilter(t, program, seccompInput{arch: seccompAuditArchX86_64, nr: nr})
		if got != errnoEPERM {
			t.Fatalf("syscall %d returned %#x, want EPERM", nr, got)
		}
	}
	// Ordinary syscalls stay allowed.
	for _, nr := range []uint32{0, 1, 2, 59, 257} {
		if got := runSeccompFilter(t, program, seccompInput{arch: seccompAuditArchX86_64, nr: nr}); got != seccompRetAllow {
			t.Fatalf("syscall %d returned %#x, want allow", nr, got)
		}
	}
	// A syscall arriving through the x32 ABI must not slip past the deny list.
	if got := runSeccompFilter(t, program, seccompInput{arch: seccompAuditArchX86_64, nr: x32SyscallBit | 0}); got != errnoEPERM {
		t.Fatalf("x32 syscall returned %#x, want EPERM", got)
	}
	// An unexpected ABI is fatal instead of silently unfiltered.
	if got := runSeccompFilter(t, program, seccompInput{arch: seccompAuditArchAarch64, nr: 0}); got != seccompRetKillProcess {
		t.Fatalf("foreign arch returned %#x, want KILL", got)
	}
}

func TestSeccompFilterBlocksDatagramSocketsOnly(t *testing.T) {
	program, err := buildSeccompFilter(amd64SeccompSpec(true))
	if err != nil {
		t.Fatal(err)
	}
	const errnoEPERM = seccompRetErrno | seccompErrnoEPERM
	socket := func(domain, sockType uint64) uint32 {
		return runSeccompFilter(t, program, seccompInput{
			arch: seccompAuditArchX86_64,
			nr:   41,
			args: [6]uint64{domain, sockType},
		})
	}
	if got := socket(afINET, sockDgram|0x80000); got != errnoEPERM {
		t.Fatalf("AF_INET SOCK_DGRAM|SOCK_CLOEXEC=%#x, want EPERM", got)
	}
	if got := socket(afINET6, sockDgram); got != errnoEPERM {
		t.Fatalf("AF_INET6 SOCK_DGRAM=%#x, want EPERM", got)
	}
	if got := socket(afINET, 1); got != seccompRetAllow {
		t.Fatalf("AF_INET SOCK_STREAM=%#x, want allow", got)
	}
	if got := socket(1, sockDgram); got != seccompRetAllow {
		t.Fatalf("AF_UNIX SOCK_DGRAM=%#x, want allow", got)
	}
	// With the block disabled, UDP sockets stay allowed.
	plain, err := buildSeccompFilter(amd64SeccompSpec(false))
	if err != nil {
		t.Fatal(err)
	}
	if got := runSeccompFilter(t, plain, seccompInput{arch: seccompAuditArchX86_64, nr: 41, args: [6]uint64{afINET, sockDgram}}); got != seccompRetAllow {
		t.Fatalf("UDP socket without egress enforcement=%#x, want allow", got)
	}
}

func TestSeccompFilterArm64(t *testing.T) {
	spec := seccompFilterSpec{
		Arch:                 seccompAuditArchAarch64,
		DeniedSyscalls:       []uint32{117, 40, 425},
		SocketSyscall:        198,
		BlockDatagramSockets: true,
	}
	program, err := buildSeccompFilter(spec)
	if err != nil {
		t.Fatal(err)
	}
	const errnoEPERM = seccompRetErrno | seccompErrnoEPERM
	if got := runSeccompFilter(t, program, seccompInput{arch: seccompAuditArchAarch64, nr: 117}); got != errnoEPERM {
		t.Fatalf("ptrace on arm64=%#x, want EPERM", got)
	}
	if got := runSeccompFilter(t, program, seccompInput{arch: seccompAuditArchAarch64, nr: 63}); got != seccompRetAllow {
		t.Fatalf("read on arm64=%#x, want allow", got)
	}
	if got := runSeccompFilter(t, program, seccompInput{arch: seccompAuditArchX86_64, nr: 0}); got != seccompRetKillProcess {
		t.Fatalf("arm64 filter on an amd64 process=%#x, want KILL", got)
	}
	// arm64 has no x32 ABI, so the deny list must not reject high numbers.
	if got := runSeccompFilter(t, program, seccompInput{arch: seccompAuditArchAarch64, nr: x32SyscallBit | 7}); got != seccompRetAllow {
		t.Fatalf("high syscall number on arm64=%#x, want allow", got)
	}
}

func TestLandlockSpecCarriesSeccompAndProxy(t *testing.T) {
	spec := landlockSpec("echo hi", SandboxOptions{Network: false}, 4)
	if !spec.EgressProxy {
		t.Fatal("a network-denied command must be routed through the egress proxy")
	}
	if spec.Seccomp != seccompFilterAvailable() {
		t.Fatalf("spec.Seccomp=%v, probe=%v", spec.Seccomp, seccompFilterAvailable())
	}
	if spec.SeccompBlockUDP != (spec.Seccomp && spec.EgressProxy) {
		t.Fatalf("UDP socket blocking must follow seccomp+proxy: %+v", spec)
	}
	allowed := landlockSpec("echo hi", SandboxOptions{Network: true, EgressAllow: []string{"api.example.com"}}, 4)
	if !allowed.EgressProxy || len(allowed.EgressAllow) != 1 {
		t.Fatalf("an explicit allowlist must enable the proxy even with network allowed: %+v", allowed)
	}
	open := landlockSpec("echo hi", SandboxOptions{Network: true}, 4)
	if open.EgressProxy {
		t.Fatal("network allowed without an allowlist must not start the proxy")
	}
}

func TestLandlockPlanNoteReportsLayers(t *testing.T) {
	note := landlockPlanNote(SandboxOptions{}, 4)
	if !strings.Contains(note, "禁止 TCP") || !strings.Contains(note, "UDP") {
		t.Fatalf("note must state the TCP/UDP boundary: %q", note)
	}
	if !strings.Contains(note, "出口代理") {
		t.Fatalf("note must describe the egress proxy: %q", note)
	}
	claimsSeccomp := strings.Contains(note, "seccomp-bpf：拒绝")
	if claimsSeccomp != seccompFilterAvailable() {
		t.Fatalf("note seccomp claim=%v but probe=%v: %q", claimsSeccomp, seccompFilterAvailable(), note)
	}
	allowed := landlockPlanNote(SandboxOptions{Network: true, EgressAllow: []string{"api.example.com:443"}}, 4)
	if !strings.Contains(allowed, "按出口白名单经代理放行") || !strings.Contains(allowed, "api.example.com:443") {
		t.Fatalf("network-allowed allowlist note must state the policy: %q", allowed)
	}
	invalid := landlockPlanNote(SandboxOptions{EgressAllow: []string{"bad host"}}, 4)
	if !strings.Contains(invalid, "忽略 1 项无效出口白名单") {
		t.Fatalf("invalid allowlist entries must be reported: %q", invalid)
	}
}

func TestLandlockNetHandledMask(t *testing.T) {
	full := landlockAccessNetBindTCP | landlockAccessNetConnectTCP
	cases := []struct {
		name string
		spec sandboxExecSpec
		abi  int
		want uint64
	}{
		{"network denied", sandboxExecSpec{Network: false}, 4, full},
		{"network denied with proxy", sandboxExecSpec{Network: false, EgressProxy: true}, 4, full},
		{"network allowed", sandboxExecSpec{Network: true}, 4, 0},
		{"network allowed with proxy", sandboxExecSpec{Network: true, EgressProxy: true}, 4, landlockAccessNetConnectTCP},
		{"abi 3 has no tcp rules", sandboxExecSpec{Network: false, EgressProxy: true}, 3, 0},
	}
	for _, tc := range cases {
		if got := landlockNetHandledMask(tc.spec, tc.abi); got != tc.want {
			t.Errorf("%s: mask=%#x, want %#x", tc.name, got, tc.want)
		}
	}
}

func TestSandboxStatusLabelForLayers(t *testing.T) {
	cases := []struct {
		kind    SandboxKind
		seccomp bool
		want    string
	}{
		{SandboxBubblewrap, false, "bwrap+net-off"},
		{SandboxBubblewrap, true, "bwrap+net-off+seccomp"},
		{SandboxLandlock, false, "landlock+egress"},
		{SandboxLandlock, true, "landlock+seccomp+egress"},
		{SandboxSeatbelt, false, "seatbelt"},
		{SandboxAppContainer, false, "appcontainer (shell: jobobject-only)"},
		{SandboxRestrictedToken, true, "restricted-token (shell: jobobject-only)"},
		{SandboxUnsupported, false, "unsupported"},
	}
	for _, tc := range cases {
		if got := sandboxStatusLabelFor(tc.kind, tc.seccomp); got != tc.want {
			t.Errorf("%s seccomp=%v: label=%q, want %q", tc.kind, tc.seccomp, got, tc.want)
		}
	}
}
