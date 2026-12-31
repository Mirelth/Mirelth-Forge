package security

import "testing"

func TestSeccompBlocksClone3AndIoctlTIOCSTI(t *testing.T) {
	spec := seccompFilterSpec{
		Arch:                seccompAuditArchX86_64,
		DeniedSyscalls:      []uint32{435}, // clone3 on x86_64
		DeniedIoctlRequests: []uint32{0x5412},
		IoctlSyscall:        16, // ioctl on x86_64
	}
	program, err := buildSeccompFilter(spec)
	if err != nil {
		t.Fatal(err)
	}
	deny := uint32(seccompRetErrno | seccompErrnoEPERM)
	base := seccompInput{arch: seccompAuditArchX86_64}
	in := base
	in.nr = 435
	if got := runSeccompFilter(t, program, in); got != deny {
		t.Fatalf("clone3 result = %#x, want deny", got)
	}
	in = base
	in.nr = 16
	in.args[1] = 0x5412
	if got := runSeccompFilter(t, program, in); got != deny {
		t.Fatalf("ioctl TIOCSTI result = %#x, want deny", got)
	}
	in = base
	in.nr = 16
	in.args[1] = 0x5401 // TCGETS-like ioctl stays allowed
	if got := runSeccompFilter(t, program, in); got != seccompRetAllow {
		t.Fatalf("other ioctl result = %#x, want allow", got)
	}
	if _, err := buildSeccompFilter(seccompFilterSpec{Arch: seccompAuditArchX86_64, DeniedIoctlRequests: []uint32{1}}); err == nil {
		t.Fatal("ioctl deny list without ioctl syscall number should error")
	}
}
