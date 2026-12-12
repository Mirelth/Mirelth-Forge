package security

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// ---- OS-level Command Sandbox ----

type SandboxKind string

const (
	SandboxSeatbelt   SandboxKind = "seatbelt"
	SandboxBubblewrap SandboxKind = "bwrap"
	// SandboxLandlock applies filesystem (and, from ABI 4, TCP) rules through
	// the forge sandbox wrapper when bwrap is missing.
	SandboxLandlock SandboxKind = "landlock"
	// SandboxRestrictedToken is the Windows write isolation level: a
	// write-restricted token plus a per-user capability SID granted on the
	// writable roots. Writes outside cwd/temp are denied by the ACL check.
	SandboxRestrictedToken SandboxKind = "restricted-token"
	// SandboxJobObject only cleans up the process tree; it isolates nothing.
	SandboxJobObject   SandboxKind = "jobobject-only"
	SandboxUnsupported SandboxKind = "unsupported"
)

type SandboxPlan struct {
	Kind SandboxKind
	File string
	Args []string
	// Network records whether the plan permits network access.
	Network bool
	Note    string
}

type SandboxOptions struct {
	Cwd           string
	DataDir       string
	Network       bool
	ExtraWritable []string
}

// HasRealIsolation reports whether the plan can stand in for "no approval
// needed": the command runs wrapped, filesystem access is confined, and when
// Network=false the network is confined too. The Windows write-restricted token
// isolates writes only (reads and network stay open), so it is deliberately not
// a real isolation for this gate; callers that want write confinement regardless
// of approvals still run plan.File whenever it is set.
func (p SandboxPlan) HasRealIsolation() bool {
	switch p.Kind {
	case SandboxSeatbelt, SandboxBubblewrap:
		return p.File != ""
	case SandboxLandlock:
		return p.File != "" && landlockApprovalFree(landlockABI(), p.Network)
	}
	return false
}

// WriteIsolated reports whether writes outside the writable roots are denied by
// a real OS mechanism (seatbelt/bwrap/landlock rules, or the Windows token ACL).
func (p SandboxPlan) WriteIsolated() bool {
	switch p.Kind {
	case SandboxSeatbelt, SandboxBubblewrap, SandboxLandlock, SandboxRestrictedToken:
		return p.File != ""
	}
	return false
}

// Label renders the effective isolation level for status displays.
func (p SandboxPlan) Label() string {
	if p.Kind == SandboxBubblewrap && !p.Network {
		return "bwrap+net-off"
	}
	return string(p.Kind)
}

func isInsideDir(base, target string) bool {
	if base == "" || target == "" {
		return false
	}
	absBase, err1 := filepath.Abs(base)
	absTarget, err2 := filepath.Abs(target)
	if err1 != nil || err2 != nil {
		return false
	}
	return withinReal(absBase, absTarget)
}

// SensitiveReadDenyPaths returns credential/key directories and files outside cwd
// that should be blocked from reads inside OS command sandboxes.
func SensitiveReadDenyPaths(cwd, dataDir string) (dirs []string, files []string) {
	home, _ := os.UserHomeDir()
	seenDir := map[string]bool{}
	seenFile := map[string]bool{}
	addDir := func(p string) {
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil || isInsideDir(cwd, abs) {
			return
		}
		if !seenDir[abs] {
			seenDir[abs] = true
			dirs = append(dirs, abs)
		}
		if realP, rerr := filepath.EvalSymlinks(abs); rerr == nil && !isInsideDir(cwd, realP) && !seenDir[realP] {
			seenDir[realP] = true
			dirs = append(dirs, realP)
		}
	}
	addFile := func(p string) {
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil || isInsideDir(cwd, abs) {
			return
		}
		if !seenFile[abs] {
			seenFile[abs] = true
			files = append(files, abs)
		}
		if realP, rerr := filepath.EvalSymlinks(abs); rerr == nil && !isInsideDir(cwd, realP) && !seenFile[realP] {
			seenFile[realP] = true
			files = append(files, realP)
		}
	}
	if home != "" {
		for _, d := range []string{".ssh", ".aws", ".gnupg", ".kube", ".docker"} {
			addDir(filepath.Join(home, d))
		}
		for _, f := range []string{
			filepath.Join(home, ".forge", "credentials.json"),
			filepath.Join(home, ".netrc"),
			filepath.Join(home, ".git-credentials"),
			filepath.Join(home, ".npmrc"),
			filepath.Join(home, ".pypirc"),
		} {
			addFile(f)
		}
	}
	if dataDir != "" {
		addFile(filepath.Join(dataDir, "credentials.json"))
	}
	return dirs, files
}

// DetectSandbox reports the isolation level actually available on this host.
// The result is cached: detection is stable for the lifetime of the process and
// the TUI renders it on every frame.
func DetectSandbox() SandboxKind {
	detectOnce.Do(func() {
		detectedSandbox = detectSandboxKind()
	})
	return detectedSandbox
}

var (
	detectOnce      sync.Once
	detectedSandbox SandboxKind
)

// SandboxStatusLabel renders the level shown in the TUI: the mechanism plus the
// default network policy (commands request network explicitly; the default is
// denied). Levels that cannot mediate the whole network say so by omitting the
// suffix: Landlock only restricts TCP, so it never renders as net-off.
func SandboxStatusLabel() string {
	switch kind := DetectSandbox(); kind {
	case SandboxBubblewrap:
		return "bwrap+net-off"
	case SandboxLandlock:
		// Landlock mediates TCP only; UDP stays open on every ABI, so the status
		// must not claim a network-off level.
		return "landlock"
	default:
		return string(kind)
	}
}

func SeatbeltQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

func SeatbeltProfile(opts SandboxOptions) string {
	writable := []string{
		opts.Cwd, os.TempDir(), "/private/tmp", "/dev/null", "/dev/zero", "/dev/random", "/dev/urandom",
	}
	writable = append(writable, opts.ExtraWritable...)
	lines := []string{
		"(version 1)",
		"(deny default)",
		"(allow process-exec*)",
		"(allow process-fork)",
		"(allow signal (target self))",
		"(allow sysctl-read)",
		"(allow mach-lookup)",
		"(allow file-read*)",
	}
	denyDirs, denyFiles := SensitiveReadDenyPaths(opts.Cwd, opts.DataDir)
	for _, d := range denyDirs {
		lines = append(lines, fmt.Sprintf("(deny file-read* (subpath %s))", SeatbeltQuote(d)))
	}
	for _, f := range denyFiles {
		lines = append(lines, fmt.Sprintf("(deny file-read* (literal %s))", SeatbeltQuote(f)))
	}
	for _, p := range writable {
		lines = append(lines, fmt.Sprintf("(allow file-write* (subpath %s))", SeatbeltQuote(p)))
	}
	lines = append(lines,
		`(allow file-write-data (literal "/dev/null"))`,
		`(allow file-ioctl (literal "/dev/null"))`,
	)
	if opts.Network {
		lines = append(lines, "(allow network*)")
	}
	return strings.Join(lines, "\n")
}

func PlanSandbox(command string, opts SandboxOptions) SandboxPlan {
	return planDetectedSandbox(command, opts)
}

// planSandboxForKind builds the plan for an already-detected kind. It is split
// out so tests can assert each isolation level deterministically.
func planSandboxForKind(kind SandboxKind, command string, opts SandboxOptions) SandboxPlan {
	switch kind {
	case SandboxSeatbelt:
		netLabel := "禁止"
		if opts.Network {
			netLabel = "允许"
		}
		return SandboxPlan{
			Kind:    kind,
			File:    "sandbox-exec",
			Args:    []string{"-p", SeatbeltProfile(opts), "/bin/sh", "-c", command},
			Network: opts.Network,
			Note:    fmt.Sprintf("OS 沙箱：macOS Seatbelt（可写=工作目录+临时目录，网络=%s）", netLabel),
		}
	case SandboxBubblewrap:
		args := []string{
			"--ro-bind", "/", "/",
			"--dev", "/dev",
			"--proc", "/proc",
			"--tmpfs", "/tmp",
			"--bind", opts.Cwd, opts.Cwd,
			"--chdir", opts.Cwd,
			"--die-with-parent",
			"--new-session",
		}
		denyDirs, denyFiles := SensitiveReadDenyPaths(opts.Cwd, opts.DataDir)
		for _, d := range denyDirs {
			if info, err := os.Stat(d); err == nil && info.IsDir() {
				args = append(args, "--tmpfs", d)
			}
		}
		for _, f := range denyFiles {
			if info, err := os.Stat(f); err == nil && !info.IsDir() {
				args = append(args, "--ro-bind", "/dev/null", f)
			}
		}
		for _, dir := range opts.ExtraWritable {
			args = append(args, "--bind", dir, dir)
		}
		if !opts.Network {
			args = append(args, "--unshare-net")
		}
		args = append(args, "--", "/bin/sh", "-c", command)
		netLabel := "禁止"
		if opts.Network {
			netLabel = "允许"
		}
		return SandboxPlan{
			Kind:    kind,
			File:    "bwrap",
			Args:    args,
			Network: opts.Network,
			Note:    fmt.Sprintf("OS 沙箱：bubblewrap（可写=工作目录+私有/tmp，网络=%s）", netLabel),
		}
	case SandboxLandlock:
		return planLandlockSandbox(command, opts)
	case SandboxRestrictedToken:
		return planRestrictedTokenSandbox(command, opts)
	case SandboxJobObject:
		return SandboxPlan{
			Kind: kind,
			Note: "仅提供 Windows 进程树清理（超时/取消时终止子进程），无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
		}
	default:
		return SandboxPlan{
			Kind: SandboxUnsupported,
			Note: "未检测到 sandbox-exec / bwrap / Landlock / Windows 受限令牌：无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
		}
	}
}

// ---- Synth v8.0 Ed25519 Signed WASM Sandbox (INV-0) ----

type WASMPluginGate struct {
	pinned map[string]bool
}

func NewWASMPluginGate(pubKeys ...[]byte) *WASMPluginGate {
	m := make(map[string]bool, len(pubKeys))
	for _, k := range pubKeys {
		if len(k) > 0 {
			m[string(k)] = true
		}
	}
	return &WASMPluginGate{pinned: m}
}

func (g *WASMPluginGate) AddTrustedKey(pub []byte) {
	if len(pub) > 0 {
		g.pinned[string(pub)] = true
	}
}

func (g *WASMPluginGate) Verify(artifact, sig, pub []byte) error {
	if len(sig) == 0 || len(pub) == 0 {
		return fmt.Errorf("拒绝注册：WASM 插件缺少签名或公钥")
	}
	if len(g.pinned) == 0 {
		return fmt.Errorf("拒绝注册：受信公钥钉扎集合为空（fail-closed）")
	}
	if !g.pinned[string(pub)] {
		return fmt.Errorf("拒绝注册：签名公钥指纹 %s 不在受信钉扎集合中", synth.WASMKeyFingerprint(pub))
	}
	if err := synth.WASMVerifySignature(artifact, sig, pub); err != nil {
		sum := sha256.Sum256(artifact)
		return fmt.Errorf("拒绝注册：Ed25519 验签失败（sha256=%s）：%w", hex.EncodeToString(sum[:8]), err)
	}
	return nil
}

type WASMHost struct {
	Sandbox *synth.WASMSandbox
	Adapter *synth.WASMToolAdapter
	Gate    *WASMPluginGate
	Tools   []synth.Tool
}

func NewWASMHost(pubKeys ...[]byte) *WASMHost {
	sb := synth.NewWASMSandbox(synth.DefaultWASMSandboxConfig())
	return &WASMHost{
		Sandbox: sb,
		Adapter: synth.NewWASMToolAdapter(sb),
		Gate:    NewWASMPluginGate(pubKeys...),
	}
}

func (h *WASMHost) LoadSignedTool(ctx context.Context, meta synth.WASMToolMetadata, wasmBytes []byte) (synth.Tool, error) {
	if err := h.Gate.Verify(wasmBytes, meta.Signature, meta.PublicKey); err != nil {
		return nil, err
	}
	if err := h.Adapter.RegisterTool(ctx, meta, wasmBytes); err != nil {
		return nil, fmt.Errorf("WASM 沙箱注册失败：%w", err)
	}
	tool, err := h.Adapter.AsTool(meta.Name)
	if err != nil {
		return nil, fmt.Errorf("WASM 工具适配失败：%w", err)
	}
	h.Tools = append(h.Tools, tool)
	return tool, nil
}

// LoadFromDir scans <cwd>/.forge/wasm/*.wasm accompanied by <name>.meta.json and <name>.sig.
func (h *WASMHost) LoadFromDir(ctx context.Context, dir string) ([]string, []error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	var loaded []string
	var errs []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".wasm") {
			continue
		}
		base := strings.TrimSuffix(entry.Name(), ".wasm")
		wasmBytes, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		metaBytes, err := os.ReadFile(filepath.Join(dir, base+".meta.json"))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s 缺少 .meta.json：%w", entry.Name(), err))
			continue
		}
		var meta synth.WASMToolMetadata
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			errs = append(errs, fmt.Errorf("%s 元数据损坏：%w", entry.Name(), err))
			continue
		}
		if len(meta.Signature) == 0 {
			if sigRaw, err := os.ReadFile(filepath.Join(dir, base+".sig")); err == nil {
				meta.Signature = sigRaw
			}
		}
		tool, err := h.LoadSignedTool(ctx, meta, wasmBytes)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		loaded = append(loaded, tool.Name())
	}
	return loaded, errs
}

func (h *WASMHost) Close() error {
	if h != nil && h.Sandbox != nil {
		return h.Sandbox.Close()
	}
	return nil
}

// TrustedWASMKey stores a user-pinned Ed25519 public key for WASM plugins.
type TrustedWASMKey struct {
	Label        string `json:"label,omitempty"`
	Fingerprint  string `json:"fingerprint"`
	PublicKeyB64 string `json:"publicKeyB64"`
	AddedAt      int64  `json:"addedAt"`
}

func trustedWASMKeysPath(dataDir string) string {
	return filepath.Join(dataDir, "trusted-wasm-keys.json")
}

// LoadTrustedWASMKeys reads pinned Ed25519 public keys from <dataDir>/trusted-wasm-keys.json.
func LoadTrustedWASMKeys(dataDir string) ([][]byte, []TrustedWASMKey) {
	if dataDir == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(trustedWASMKeysPath(dataDir))
	if err != nil {
		return nil, nil
	}
	var records []TrustedWASMKey
	if json.Unmarshal(raw, &records) != nil {
		return nil, nil
	}
	var keys [][]byte
	var valid []TrustedWASMKey
	for _, rec := range records {
		pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rec.PublicKeyB64))
		if err != nil || len(pub) == 0 {
			continue
		}
		if rec.Fingerprint == "" {
			rec.Fingerprint = synth.WASMKeyFingerprint(pub)
		}
		keys = append(keys, pub)
		valid = append(valid, rec)
	}
	return keys, valid
}

// SaveTrustedWASMKey pins an Ed25519 public key into <dataDir>/trusted-wasm-keys.json (0600).
func SaveTrustedWASMKey(dataDir, label string, pub []byte) (string, error) {
	if dataDir == "" {
		return "", fmt.Errorf("未设置 DataDir")
	}
	if len(pub) == 0 {
		return "", fmt.Errorf("公钥不能为空")
	}
	fp := synth.WASMKeyFingerprint(pub)
	b64 := base64.StdEncoding.EncodeToString(pub)
	_, existing := LoadTrustedWASMKeys(dataDir)
	for _, rec := range existing {
		if rec.PublicKeyB64 == b64 {
			return fp, nil
		}
	}
	existing = append(existing, TrustedWASMKey{
		Label:        strings.TrimSpace(label),
		Fingerprint:  fp,
		PublicKeyB64: b64,
		AddedAt:      time.Now().UnixMilli(),
	})
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(existing, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(trustedWASMKeysPath(dataDir), append(data, '\n'), 0o600); err != nil {
		return "", err
	}
	return fp, nil
}

type wasmPluginArtifact struct {
	fileBase  string
	wasmBytes []byte
	meta      synth.WASMToolMetadata
}

func scanWASMDirArtifacts(wasmDir string) ([]wasmPluginArtifact, []error) {
	entries, err := os.ReadDir(wasmDir)
	if err != nil {
		return nil, nil
	}
	var out []wasmPluginArtifact
	var errs []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".wasm") {
			continue
		}
		base := strings.TrimSuffix(entry.Name(), ".wasm")
		wasmBytes, err := os.ReadFile(filepath.Join(wasmDir, entry.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		metaBytes, err := os.ReadFile(filepath.Join(wasmDir, base+".meta.json"))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s 缺少 .meta.json：%w", entry.Name(), err))
			continue
		}
		var meta synth.WASMToolMetadata
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			errs = append(errs, fmt.Errorf("%s 元数据损坏：%w", entry.Name(), err))
			continue
		}
		if len(meta.Signature) == 0 {
			if sigRaw, err := os.ReadFile(filepath.Join(wasmDir, base+".sig")); err == nil {
				meta.Signature = sigRaw
			}
		}
		out = append(out, wasmPluginArtifact{fileBase: base, wasmBytes: wasmBytes, meta: meta})
	}
	return out, errs
}

// TrustProjectWASMDir verifies Ed25519 signatures for plugins in wasmDir and pins
// their public keys into <dataDir>/trusted-wasm-keys.json.
func TrustProjectWASMDir(dataDir, wasmDir string) (pluginNames []string, fingerprints []string, err error) {
	artifacts, errs := scanWASMDirArtifacts(wasmDir)
	if len(artifacts) == 0 {
		if len(errs) > 0 {
			return nil, nil, errs[0]
		}
		return nil, nil, fmt.Errorf("未在 %s 中发现可信任的 WASM 插件", wasmDir)
	}
	seenFP := map[string]bool{}
	for _, art := range artifacts {
		if len(art.meta.Signature) == 0 || len(art.meta.PublicKey) == 0 {
			return nil, nil, fmt.Errorf("%s 缺少签名或公钥", art.fileBase)
		}
		if verr := synth.WASMVerifySignature(art.wasmBytes, art.meta.Signature, art.meta.PublicKey); verr != nil {
			return nil, nil, fmt.Errorf("%s Ed25519 验签失败：%w", art.fileBase, verr)
		}
		label := art.meta.Name
		if label == "" {
			label = art.fileBase
		}
		fp, serr := SaveTrustedWASMKey(dataDir, label, art.meta.PublicKey)
		if serr != nil {
			return nil, nil, serr
		}
		pluginNames = append(pluginNames, label)
		if !seenFP[fp] {
			seenFP[fp] = true
			fingerprints = append(fingerprints, fp)
		}
	}
	return pluginNames, fingerprints, nil
}

// PendingWASMNotice reports untrusted or unverified .wasm artifacts in wasmDir.
func PendingWASMNotice(dataDir, wasmDir string) string {
	artifacts, errs := scanWASMDirArtifacts(wasmDir)
	if len(artifacts) == 0 && len(errs) == 0 {
		return ""
	}
	keys, _ := LoadTrustedWASMKeys(dataDir)
	gate := NewWASMPluginGate(keys...)
	untrusted := len(errs)
	for _, art := range artifacts {
		if gate.Verify(art.wasmBytes, art.meta.Signature, art.meta.PublicKey) != nil {
			untrusted++
		}
	}
	if untrusted == 0 {
		return ""
	}
	return fmt.Sprintf("检测到 %d 个未信任或待验证的 WASM 插件（.forge/wasm/*.wasm 已隔离，输入 /wasm-trust 验证签名并钉扎公钥）", untrusted)
}

// BuildSampleAuditWASM builds a valid zero-external-toolchain WASM plugin implementing
// memory / alloc / tool_execute / free for offline self-tests and verification.
func BuildSampleAuditWASM() []byte {
	const (
		sectionType     = 0x01
		sectionFunction = 0x03
		sectionMemory   = 0x05
		sectionExport   = 0x07
		sectionCode     = 0x0a
		sectionData     = 0x0b
		valI32          = 0x7f
		exportFunc      = 0x00
		exportMem       = 0x02
		opBlock         = 0x02
		opLoop          = 0x03
		opEnd           = 0x0b
		opBr            = 0x0c
		opBrIf          = 0x0d
		opLocalGet      = 0x20
		opLocalSet      = 0x21
		opI32Const      = 0x41
		opI32Add        = 0x6a
		opI32And        = 0x71
		opI32ShrU       = 0x76
		opI32GeU        = 0x4f
		opI32Load8U     = 0x2d
		opI32Store8     = 0x3a
		voidBlock       = 0x40
		payloadTmpl     = `{"content":"wasm-audit-digest:checksum=__","is_error":false}`
		hexTable        = "0123456789abcdef"
		allocBase       = 256
	)
	var buf []byte
	buf = append(buf, 0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00)
	appendSection := func(id byte, payload []byte) {
		buf = append(buf, id)
		buf = appendULEB(buf, uint32(len(payload)))
		buf = append(buf, payload...)
	}
	appendSection(sectionType, []byte{
		0x03,
		0x60, 0x02, valI32, valI32, 0x02, valI32, valI32,
		0x60, 0x01, valI32, 0x01, valI32,
		0x60, 0x02, valI32, valI32, 0x00,
	})
	appendSection(sectionFunction, []byte{0x03, 0x01, 0x00, 0x02})
	appendSection(sectionMemory, []byte{0x01, 0x00, 0x01})
	exportEntry := func(name string, kind byte, idx uint32) []byte {
		var e []byte
		e = appendULEB(e, uint32(len(name)))
		e = append(e, name...)
		e = append(e, kind)
		return appendULEB(e, idx)
	}
	var exports []byte
	exports = append(exports, 0x04)
	exports = append(exports, exportEntry("memory", exportMem, 0)...)
	exports = append(exports, exportEntry("alloc", exportFunc, 0)...)
	exports = append(exports, exportEntry("tool_execute", exportFunc, 1)...)
	exports = append(exports, exportEntry("free", exportFunc, 2)...)
	appendSection(sectionExport, exports)

	codeEntry := func(body []byte) []byte {
		var e []byte
		e = appendULEB(e, uint32(len(body)))
		return append(e, body...)
	}
	var allocBody []byte
	allocBody = append(allocBody, 0x00, opI32Const)
	allocBody = appendSLEB(allocBody, allocBase)
	allocBody = append(allocBody, opEnd)

	placeholderOffset := strings.Index(payloadTmpl, "__")
	hexOffset := len(payloadTmpl)
	var execBody []byte
	execBody = append(execBody, 0x01, 0x02, valI32)
	execBody = append(execBody, opI32Const, 0x00, opLocalSet, 0x02)
	execBody = append(execBody, opI32Const, 0x00, opLocalSet, 0x03)
	execBody = append(execBody, opBlock, voidBlock, opLoop, voidBlock)
	execBody = append(execBody, opLocalGet, 0x02, opLocalGet, 0x01, opI32GeU, opBrIf, 0x01)
	execBody = append(execBody, opLocalGet, 0x03, opLocalGet, 0x00, opLocalGet, 0x02, opI32Add, opI32Load8U, 0x00, 0x00, opI32Add, opLocalSet, 0x03)
	execBody = append(execBody, opLocalGet, 0x02, opI32Const, 0x01, opI32Add, opLocalSet, 0x02)
	execBody = append(execBody, opBr, 0x00, opEnd, opEnd)

	execBody = append(execBody, opI32Const)
	execBody = appendSLEB(execBody, int32(placeholderOffset))
	execBody = append(execBody, opI32Const)
	execBody = appendSLEB(execBody, int32(hexOffset))
	execBody = append(execBody, opLocalGet, 0x03, opI32Const, 0x04, opI32ShrU, opI32Const, 0x0f, opI32And)
	execBody = append(execBody, opI32Add, opI32Load8U, 0x00, 0x00, opI32Store8, 0x00, 0x00)

	execBody = append(execBody, opI32Const)
	execBody = appendSLEB(execBody, int32(placeholderOffset+1))
	execBody = append(execBody, opI32Const)
	execBody = appendSLEB(execBody, int32(hexOffset))
	execBody = append(execBody, opLocalGet, 0x03, opI32Const, 0x0f, opI32And)
	execBody = append(execBody, opI32Add, opI32Load8U, 0x00, 0x00, opI32Store8, 0x00, 0x00)

	execBody = append(execBody, opI32Const, 0x00, opI32Const)
	execBody = appendSLEB(execBody, int32(len(payloadTmpl)))
	execBody = append(execBody, opEnd)

	var codes []byte
	codes = append(codes, 0x03)
	codes = append(codes, codeEntry(allocBody)...)
	codes = append(codes, codeEntry(execBody)...)
	codes = append(codes, codeEntry([]byte{0x00, opEnd})...)
	appendSection(sectionCode, codes)

	dataBytes := append([]byte(payloadTmpl), []byte(hexTable)...)
	var dataSec []byte
	dataSec = append(dataSec, 0x01, 0x00, opI32Const, 0x00, opEnd)
	dataSec = appendULEB(dataSec, uint32(len(dataBytes)))
	dataSec = append(dataSec, dataBytes...)
	appendSection(sectionData, dataSec)
	return buf
}

func appendULEB(dst []byte, v uint32) []byte {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		dst = append(dst, b)
		if v == 0 {
			return dst
		}
	}
}

func appendSLEB(dst []byte, v int32) []byte {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		more := !((v == 0 && (b&0x40) == 0) || (v == -1 && (b&0x40) != 0))
		if more {
			b |= 0x80
		}
		dst = append(dst, b)
		if !more {
			return dst
		}
	}
}
