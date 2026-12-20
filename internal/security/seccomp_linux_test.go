//go:build linux

package security

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestSeccompDenyListCoversEscapePrimitives(t *testing.T) {
	names := seccompDeniedSyscallNames()
	required := []string{
		"ptrace", "mount", "umount2", "pivot_root", "chroot",
		"io_uring_setup", "io_uring_enter", "io_uring_register",
		"bpf", "perf_event_open", "userfaultfd",
		"kexec_load", "init_module", "finit_module", "delete_module",
		"process_vm_readv", "process_vm_writev", "open_by_handle_at",
		"keyctl", "unshare", "setns", "swapon", "reboot",
	}
	seen := map[string]bool{}
	for _, name := range names {
		seen[name] = true
	}
	for _, name := range required {
		if !seen[name] {
			t.Fatalf("deny list is missing %q: %v", name, names)
		}
	}
	numbers := map[uint32]bool{}
	for _, entry := range seccompDeniedSyscalls() {
		if entry.nr == 0 {
			t.Fatalf("syscall %q resolved to number 0", entry.name)
		}
		if numbers[entry.nr] {
			t.Fatalf("syscall %q duplicates number %d", entry.name, entry.nr)
		}
		numbers[entry.nr] = true
	}
	if _, err := seccompFilterSpecForRuntime(false); err != nil {
		t.Fatalf("filter spec for %s: %v", runtime.GOARCH, err)
	}
}

// TestSeccompReexecChildHelper re-execs the test binary so the filter can be
// installed in a throwaway process: applying it to the test process itself
// would leak into every later test.
func TestSeccompReexecChildHelper(t *testing.T) {
	if os.Getenv("FORGE_SECCOMP_CHILD") == "" {
		t.Skip("helper process only")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	spec, err := seccompFilterSpecForRuntime(true)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
	if err := applySeccompFilter(spec); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(4)
	}
	// Normal filesystem work must keep working under the filter.
	file, err := os.CreateTemp("", "forge-seccomp-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "temp file:", err)
		os.Exit(5)
	}
	if _, err := file.WriteString("ok"); err != nil {
		fmt.Fprintln(os.Stderr, "write:", err)
		os.Exit(6)
	}
	file.Close()
	os.Remove(file.Name())
	// ptrace must be denied with EPERM rather than killing the process.
	if _, _, errno := unix.Syscall(unix.SYS_PTRACE, unix.PTRACE_TRACEME, 0, 0); errno != unix.EPERM {
		fmt.Fprintf(os.Stderr, "ptrace errno=%v, want EPERM\n", errno)
		os.Exit(7)
	}
	// Datagram sockets are denied; streaming ones still work.
	if fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0); err == nil {
		unix.Close(fd)
		fmt.Fprintln(os.Stderr, "AF_INET SOCK_DGRAM must be denied")
		os.Exit(8)
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stream socket:", err)
		os.Exit(9)
	}
	unix.Close(fd)
	os.Exit(0)
}

func TestSeccompFilterInReexecChild(t *testing.T) {
	if !seccompFilterAvailable() {
		t.Skip("seccomp-bpf 在当前内核/容器中不可用")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSeccompReexecChildHelper$")
	cmd.Env = append(os.Environ(), "FORGE_SECCOMP_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("filtered child failed: %v\n%s", err, out)
	}
}

func TestLandlockPlanReportsRealLayers(t *testing.T) {
	plan := planLandlockSandbox("echo hi", SandboxOptions{Cwd: t.TempDir()})
	if plan.File == "" {
		t.Skipf("Landlock 不可用：%s", plan.Note)
	}
	if plan.HasRealIsolation() {
		t.Fatalf("a network-denied plan must keep the approval gate: %+v", plan)
	}
	if !plan.EgressProxy || !strings.Contains(plan.Label(), "egress") {
		t.Fatalf("network-denied plan must carry the egress proxy: %+v", plan)
	}
	if plan.Seccomp != seccompFilterAvailable() {
		t.Fatalf("plan.Seccomp=%v but probe=%v", plan.Seccomp, seccompFilterAvailable())
	}
	if !strings.Contains(plan.Note, "出口代理") {
		t.Fatalf("note must describe the proxy: %q", plan.Note)
	}
	if plan.Seccomp && !strings.Contains(plan.Note, "seccomp-bpf：拒绝") {
		t.Fatalf("note must describe the seccomp deny list: %q", plan.Note)
	}
	networked := planLandlockSandbox("echo hi", SandboxOptions{Cwd: t.TempDir(), Network: true, EgressAllow: []string{"api.example.com:443"}})
	if networked.File == "" {
		t.Skip("Landlock 不可用")
	}
	if !networked.EgressProxy || !networked.Network {
		t.Fatalf("an allowlist must keep the proxy while network stays allowed: %+v", networked)
	}
	if !strings.Contains(networked.Note, "api.example.com:443") {
		t.Fatalf("note must state the allowlist: %q", networked.Note)
	}
	if !strings.Contains(networked.Note, "代理端口") {
		t.Fatalf("network-allowed allowlist note must state the TCP port rule: %q", networked.Note)
	}
}

func TestSandboxExecSpecRoundTripWithLayers(t *testing.T) {
	spec := sandboxExecSpec{
		Kind:            string(SandboxLandlock),
		Argv:            []string{"/bin/sh", "-c", "echo ok"},
		Writable:        []string{"/work"},
		Network:         true,
		Seccomp:         true,
		SeccompBlockUDP: true,
		EgressProxy:     true,
		EgressAllow:     []string{"api.example.com:443", "*.github.com"},
	}
	encoded, err := encodeSandboxExecSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeSandboxExecSpec(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*decoded, spec) {
		t.Fatalf("round trip mismatch: %+v vs %+v", *decoded, spec)
	}
}

// TestSandboxProbeExitsZeroOnSupportedKernel re-execs the binary with the probe
// marker and requires exit 0. It deliberately does not consult
// seccompFilterAvailable(): that helper is what this test guards, so skipping on
// it would hide exactly the regression it is meant to catch (a stub winning over
// the Linux implementation through package init ordering).
func TestSandboxProbeExitsZeroOnSupportedKernel(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("no executable: %v", err)
	}
	out, runErr := exec.Command(exe, sandboxProbeArg).CombinedOutput()
	if runErr == nil {
		return
	}
	if strings.Contains(string(out), "当前平台不支持 seccomp-bpf") {
		t.Fatalf("Linux probe reached the non-Linux stub: %v\n%s", runErr, out)
	}
	t.Skipf("seccomp 在当前内核/容器中不可用（探测如实失败）：%v\n%s", runErr, out)
}
