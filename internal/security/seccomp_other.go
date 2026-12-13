//go:build !linux

package security

import "errors"

// errSeccompUnsupported marks hosts that cannot install a seccomp-bpf filter.
// The Linux build provides the real probe instead of this stub.
var errSeccompUnsupported = errors.New("当前平台不支持 seccomp-bpf")

// probeSandboxSeccomp is the non-Linux build's answer: no seccomp at all.
func probeSandboxSeccomp() error { return errSeccompUnsupported }
