package security

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Landlock access rights, mirroring include/uapi/linux/landlock.h. They are
// declared here (not in the linux-only file) so rule construction can be unit
// tested on any host.
const (
	landlockAccessExecute    uint64 = 1 << 0
	landlockAccessWriteFile  uint64 = 1 << 1
	landlockAccessReadFile   uint64 = 1 << 2
	landlockAccessReadDir    uint64 = 1 << 3
	landlockAccessRemoveDir  uint64 = 1 << 4
	landlockAccessRemoveFile uint64 = 1 << 5
	landlockAccessMakeChar   uint64 = 1 << 6
	landlockAccessMakeDir    uint64 = 1 << 7
	landlockAccessMakeReg    uint64 = 1 << 8
	landlockAccessMakeSock   uint64 = 1 << 9
	landlockAccessMakeFifo   uint64 = 1 << 10
	landlockAccessMakeBlock  uint64 = 1 << 11
	landlockAccessMakeSym    uint64 = 1 << 12
	landlockAccessRefer      uint64 = 1 << 13
	landlockAccessTruncate   uint64 = 1 << 14
	landlockAccessIoctlDev   uint64 = 1 << 15

	landlockAccessNetBindTCP    uint64 = 1 << 0
	landlockAccessNetConnectTCP uint64 = 1 << 1
)

// landlockFSMask returns the handled filesystem access rights for a ruleset of
// the given ABI. Requesting a right the running kernel does not know makes
// landlock_create_ruleset fail, so the mask is version-gated.
func landlockFSMask(abi int) uint64 {
	mask := landlockAccessExecute |
		landlockAccessWriteFile |
		landlockAccessReadFile |
		landlockAccessReadDir |
		landlockAccessRemoveDir |
		landlockAccessRemoveFile |
		landlockAccessMakeChar |
		landlockAccessMakeDir |
		landlockAccessMakeReg |
		landlockAccessMakeSock |
		landlockAccessMakeFifo |
		landlockAccessMakeBlock |
		landlockAccessMakeSym
	if abi >= 2 {
		mask |= landlockAccessRefer
	}
	if abi >= 3 {
		mask |= landlockAccessTruncate
	}
	if abi >= 5 {
		mask |= landlockAccessIoctlDev
	}
	return mask
}

// landlockRulesetAttrSize reports the struct landlock_ruleset_attr size the
// kernel accepts for the ABI. Kernels older than ABI 4 reject the larger
// struct with E2BIG, so the network field must only be included when handled.
func landlockRulesetAttrSize(abi int) int {
	if abi >= 4 {
		return 16
	}
	return 8
}

// landlockNetMask returns the handled network access rights, or 0 when the ABI
// predates network mediation.
func landlockNetMask(abi int) uint64 {
	if abi < 4 {
		return 0
	}
	return landlockAccessNetBindTCP | landlockAccessNetConnectTCP
}

// landlockReadRights is the grant applied to paths that stay readable (and,
// for directories, traversable/executable) inside the sandbox.
func landlockReadRights(mask uint64) uint64 {
	return mask & (landlockAccessExecute | landlockAccessReadFile | landlockAccessReadDir)
}

// landlockWritableRights is the full grant applied to writable roots.
func landlockWritableRights(mask uint64) uint64 {
	return mask
}

func landlockWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// landlockClassifyChild decides how the allowlist builder treats one directory
// entry: allow it wholesale, skip it (denied), or descend into it because a
// denied path lives below. Landlock rules only grant access, so sensitive
// subtrees are excluded by never granting them; their siblings are granted
// individually.
func landlockClassifyChild(child string, denyDirs, denyFiles []string) (allow bool, descend bool) {
	child = filepath.Clean(child)
	for _, d := range denyDirs {
		if filepath.Clean(d) == child {
			return false, false
		}
	}
	for _, f := range denyFiles {
		if filepath.Clean(f) == child {
			return false, false
		}
	}
	for _, d := range denyDirs {
		if landlockWithin(child, filepath.Clean(d)) {
			return false, true
		}
	}
	for _, f := range denyFiles {
		if landlockWithin(child, filepath.Clean(f)) {
			return false, true
		}
	}
	return true, false
}

// landlockAllowlist walks root and returns the paths that may be granted
// read/execute. Directories whose whole subtree is safe are granted as one
// rule; a directory that contains a denied path is descended so the denied
// entries can be omitted. It never descends into a denied subtree, and symlinks
// are resolved first so a link cannot reintroduce a denied target.
func expandWithSymlinks(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(paths)*2)
	out := make([]string, 0, len(paths)*2)
	add := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
	}
	for _, p := range paths {
		add(p)
		if realP, err := filepath.EvalSymlinks(p); err == nil {
			add(realP)
		}
	}
	return out
}

func landlockAllowlist(root string, denyDirs, denyFiles []string, readDir func(string) ([]os.DirEntry, error)) (dirs, files []string) {
	return landlockAllowlistWalk(root, expandWithSymlinks(denyDirs), expandWithSymlinks(denyFiles), readDir)
}

func landlockAllowlistWalk(root string, denyDirs, denyFiles []string, readDir func(string) ([]os.DirEntry, error)) (dirs, files []string) {
	entries, err := readDir(root)
	if err != nil {
		return nil, nil
	}
	for _, entry := range entries {
		child := filepath.Join(root, entry.Name())
		if entry.Type()&os.ModeSymlink != 0 {
			resolved, resolveErr := filepath.EvalSymlinks(child)
			if resolveErr != nil {
				continue
			}
			if allow, descend := landlockClassifyChild(resolved, denyDirs, denyFiles); !allow || descend {
				continue
			}
			info, statErr := os.Stat(resolved)
			if statErr != nil {
				continue
			}
			if info.IsDir() {
				dirs = append(dirs, resolved)
			} else {
				files = append(files, resolved)
			}
			continue
		}
		allow, descend := landlockClassifyChild(child, denyDirs, denyFiles)
		if !allow && !descend {
			continue
		}
		if descend {
			subDirs, subFiles := landlockAllowlistWalk(child, denyDirs, denyFiles, readDir)
			dirs = append(dirs, subDirs...)
			files = append(files, subFiles...)
			continue
		}
		if entry.IsDir() {
			dirs = append(dirs, child)
		} else {
			files = append(files, child)
		}
	}
	return dirs, files
}

// landlockNetPortAttr mirrors struct landlock_net_port_attr: the TCP port a
// ruleset lets a command connect to (ABI 4+).
type landlockNetPortAttr struct {
	AllowedAccess uint64
	Port          uint64
}

// landlockRuleNetPort is LANDLOCK_RULE_NET_PORT for landlock_add_rule.
const landlockRuleNetPort = 2

// landlockLayers is the extra enforcement decided for one command.
type landlockLayers struct {
	allow    []string
	policy   EgressPolicy
	invalid  []string
	proxy    bool
	seccomp  bool
	blockUDP bool
}

// landlockLayersFor decides the seccomp and egress-proxy layers for a command.
// The decisions come from the same cached host probe the plan note reports, so
// the note can never promise a layer the wrapper will not apply.
func landlockLayersFor(opts SandboxOptions) landlockLayers {
	entries := egressEntriesFor(opts)
	policy, invalid := ParseEgressPolicy(entries)
	seccomp := seccompFilterAvailable()
	proxy := egressProxyActive(opts.Network, policy)
	return landlockLayers{
		allow:    entries,
		policy:   policy,
		invalid:  invalid,
		proxy:    proxy,
		seccomp:  seccomp,
		blockUDP: seccomp && proxy,
	}
}

// landlockNetHandledMask decides which TCP access rights the ruleset mediates.
// Bind is only handled when the command may not use the network at all; with
// network allowed, the egress proxy restricts outbound connects while local
// listening sockets keep working.
func landlockNetHandledMask(spec sandboxExecSpec, abi int) uint64 {
	full := landlockNetMask(abi)
	if full == 0 {
		return 0
	}
	switch {
	case spec.EgressProxy && spec.Network:
		return landlockAccessNetConnectTCP
	case spec.EgressProxy, !spec.Network:
		return full
	}
	return 0
}

// landlockSpec builds the wrapper execution spec used by sandbox_linux.go.
// Writable paths are always granted in full; read/execute is granted for every
// path outside the sensitive deny lists; network is denied unless requested.
func landlockSpec(command string, opts SandboxOptions, abi int) sandboxExecSpec {
	denyDirs, denyFiles := SensitiveReadDenyPaths(opts.Cwd, opts.DataDir)
	layers := landlockLayersFor(opts)
	return sandboxExecSpec{
		Kind:            string(SandboxLandlock),
		Argv:            []string{"/bin/sh", "-c", command},
		Writable:        sandboxWritablePaths(opts, false, true),
		DenyDirs:        denyDirs,
		DenyFiles:       denyFiles,
		Network:         opts.Network,
		Seccomp:         layers.seccomp,
		SeccompBlockUDP: layers.blockUDP,
		EgressProxy:     layers.proxy,
		EgressAllow:     layers.allow,
	}
}

// landlockPlanNote states what the Landlock plan enforces, including the
// network caveat: Landlock only mediates TCP bind/connect, so UDP (DNS, QUIC)
// and other protocols stay open unless seccomp closes the datagram sockets.
func landlockPlanNote(opts SandboxOptions, abi int) string {
	layers := landlockLayersFor(opts)
	net := "允许"
	switch {
	case !opts.Network && landlockNetMask(abi) == 0:
		net = fmt.Sprintf("无法隔离（需要 ABI v4，当前 v%d）", abi)
	case !opts.Network && layers.proxy && layers.seccomp:
		net = "禁止 TCP（仅允许连接出口代理端口；UDP 由 seccomp 拒绝）"
	case !opts.Network && layers.proxy:
		net = "禁止 TCP（仅允许连接出口代理端口；UDP 未被过滤）"
	case !opts.Network:
		net = "禁止 TCP（UDP 等协议未隔离）"
	case layers.proxy:
		net = "按出口白名单经代理放行（TCP 仅允许连接代理端口）"
	}
	parts := []string{fmt.Sprintf("OS 沙箱：Linux Landlock ABI v%d（整盘只读+可执行，可写=工作目录+临时目录+ExtraWritable，敏感目录读=禁止，网络=%s）", abi, net)}
	if layers.seccomp {
		parts = append(parts, seccompNoteText(layers.blockUDP))
	} else {
		parts = append(parts, "seccomp-bpf 不可用（内核未启用 seccomp filter 或被容器策略阻止）：高危系统调用未过滤")
	}
	if layers.proxy {
		var sb strings.Builder
		fmt.Fprintf(&sb, "出口代理：仅回环监听，按域名白名单放行（%s），已注入 http_proxy/https_proxy/all_proxy", layers.policy.String())
		if landlockNetMask(abi) != 0 {
			sb.WriteString("；Landlock 只放行到代理端口的 TCP 连接")
		} else {
			sb.WriteString("；内核 ABI <4 没有 TCP 端口规则，代理仅靠环境变量引导（可被程序绕过）")
		}
		if !layers.seccomp {
			sb.WriteString("；seccomp 不可用，UDP 直连未被阻断")
		}
		parts = append(parts, sb.String())
	}
	if len(layers.invalid) > 0 {
		parts = append(parts, fmt.Sprintf("忽略 %d 项无效出口白名单：%s", len(layers.invalid), strings.Join(layers.invalid, ", ")))
	}
	return strings.Join(parts, "；")
}

// landlockApprovalFree reports whether a Landlock plan can replace human
// approval. Landlock network rules cover TCP bind/connect only, so UDP (DNS,
// QUIC) and raw sockets stay open on every ABI: a network-denied Landlock plan
// must keep the approval gate. When the caller explicitly allows network, the
// filesystem confinement is the whole promise and the plan qualifies.
func landlockApprovalFree(abi int, network bool) bool {
	return network && abi >= 1
}
