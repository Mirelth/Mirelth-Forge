//go:build linux

package security

import (
	"fmt"
	"math"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

// seccompDeniedSyscall is one deny-list entry. Numbers come from x/sys/unix so
// each GOARCH build resolves its own ABI table at compile time.
type seccompDeniedSyscall struct {
	name string
	nr   uint32
}

// seccompDeniedSyscalls is the hardened deny list. It targets escape and
// privilege primitives a sandboxed command never needs: tracing other
// processes, remounting/unmounting, module and kernel image loading, io_uring
// (which reaches the kernel through a different path than the filtered
// syscalls), BPF, perf, userfaultfd, cross-process memory access, key rings,
// namespace changes, and block/volume management.
func seccompDeniedSyscalls() []seccompDeniedSyscall {
	return []seccompDeniedSyscall{
		{"ptrace", unix.SYS_PTRACE},
		{"mount", unix.SYS_MOUNT},
		{"umount2", unix.SYS_UMOUNT2},
		{"pivot_root", unix.SYS_PIVOT_ROOT},
		{"chroot", unix.SYS_CHROOT},
		{"io_uring_setup", unix.SYS_IO_URING_SETUP},
		{"io_uring_enter", unix.SYS_IO_URING_ENTER},
		{"io_uring_register", unix.SYS_IO_URING_REGISTER},
		{"bpf", unix.SYS_BPF},
		{"perf_event_open", unix.SYS_PERF_EVENT_OPEN},
		{"userfaultfd", unix.SYS_USERFAULTFD},
		{"kexec_load", unix.SYS_KEXEC_LOAD},
		{"kexec_file_load", unix.SYS_KEXEC_FILE_LOAD},
		{"init_module", unix.SYS_INIT_MODULE},
		{"finit_module", unix.SYS_FINIT_MODULE},
		{"delete_module", unix.SYS_DELETE_MODULE},
		{"process_vm_readv", unix.SYS_PROCESS_VM_READV},
		{"process_vm_writev", unix.SYS_PROCESS_VM_WRITEV},
		{"open_by_handle_at", unix.SYS_OPEN_BY_HANDLE_AT},
		{"name_to_handle_at", unix.SYS_NAME_TO_HANDLE_AT},
		{"keyctl", unix.SYS_KEYCTL},
		{"add_key", unix.SYS_ADD_KEY},
		{"request_key", unix.SYS_REQUEST_KEY},
		{"unshare", unix.SYS_UNSHARE},
		{"setns", unix.SYS_SETNS},
		{"swapon", unix.SYS_SWAPON},
		{"swapoff", unix.SYS_SWAPOFF},
		{"reboot", unix.SYS_REBOOT},
		{"acct", unix.SYS_ACCT},
		{"quotactl", unix.SYS_QUOTACTL},
		{"syslog", unix.SYS_SYSLOG},
	}
}

// seccompDeniedSyscallNames lists the denied syscall names for status output.
func seccompDeniedSyscallNames() []string {
	denied := seccompDeniedSyscalls()
	names := make([]string, len(denied))
	for i, entry := range denied {
		names[i] = entry.name
	}
	return names
}

func seccompRuntimeArch() (uint32, error) {
	switch runtime.GOARCH {
	case "amd64":
		return seccompAuditArchX86_64, nil
	case "arm64":
		return seccompAuditArchAarch64, nil
	}
	return 0, fmt.Errorf("不支持的架构 %s：无法构造 seccomp 审计架构", runtime.GOARCH)
}

// seccompFilterSpecForRuntime builds the filter spec for this host.
func seccompFilterSpecForRuntime(blockDatagram bool) (seccompFilterSpec, error) {
	arch, err := seccompRuntimeArch()
	if err != nil {
		return seccompFilterSpec{}, err
	}
	denied := seccompDeniedSyscalls()
	numbers := make([]uint32, len(denied))
	for i, entry := range denied {
		numbers[i] = entry.nr
	}
	return seccompFilterSpec{
		Arch:                 arch,
		DeniedSyscalls:       numbers,
		EnosysSyscalls:       []uint32{unix.SYS_CLONE3},
		BlockDatagramSockets: blockDatagram,
		SocketSyscall:        unix.SYS_SOCKET,
		DeniedIoctlRequests:  []uint32{0x5412}, // TIOCSTI terminal injection
		IoctlSyscall:         unix.SYS_IOCTL,
	}, nil
}

// applySeccompFilter installs the deny list on the calling thread. It must run
// after every privileged setup step (ruleset creation, proxy spawn, environment
// construction) and immediately before exec, because it is irreversible.
func applySeccompFilter(spec seccompFilterSpec) error {
	program, err := buildSeccompFilter(spec)
	if err != nil {
		return err
	}
	if len(program) == 0 || len(program) > math.MaxUint16 {
		return fmt.Errorf("seccomp 过滤器指令数无效：%d", len(program))
	}
	filter := make([]unix.SockFilter, len(program))
	for i, ins := range program {
		filter[i] = unix.SockFilter{Code: ins.Code, Jt: ins.Jt, Jf: ins.Jf, K: ins.K}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS) 失败：%w", err)
	}
	fprog := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if err := unix.Prctl(unix.PR_SET_SECCOMP, uintptr(unix.SECCOMP_MODE_FILTER), uintptr(unsafe.Pointer(&fprog)), 0, 0); err != nil {
		return fmt.Errorf("prctl(PR_SET_SECCOMP, SECCOMP_MODE_FILTER) 失败：%w", err)
	}
	return nil
}

// probeSandboxSeccomp reports whether this host accepts the real filter by
// installing it in the throwaway probe child. It is dispatched by build tag, so
// no package init ordering can substitute a stub on Linux.
func probeSandboxSeccomp() error {
	spec, err := seccompFilterSpecForRuntime(false)
	if err != nil {
		return err
	}
	return applySeccompFilter(spec)
}
