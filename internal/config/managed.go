package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

//
//	Linux:   /etc/forge/
//	macOS:   /Library/Application Support/Forge/
//	Windows: %ProgramData%\Forge\
//
// Both policy.json and managed.json use the same schema and are merged when
// present. policy.json is the primary document; managed.json is intended for
// settings pinned by a separate administrator workflow. When both define
// whitelists, the intersection wins; deny lists are unioned.

const (
	managedPolicyFile  = "policy.json"
	managedPolicyFile2 = "managed.json"
)

// managedPolicyRootOverride is set only from tests in this package.
var managedPolicyRootOverride string

// managedProgramDataResolver resolves the machine-wide ProgramData known
// folder. It deliberately does not read the process environment: a caller that
// can set ProgramData could otherwise replace or hide enterprise policy.
// It is a variable so tests can exercise resolver failure and non-C: drives.
var managedProgramDataResolver = platformProgramDataDir

// ManagedToolList is a glob-based allow/deny list. A deny match always wins;
// a non-empty allow list restricts the subject to matching entries.
type ManagedToolList struct {
	Allow   []string `json:"allow,omitempty"`
	Deny    []string `json:"deny,omitempty"`
	DenyAll bool     `json:"-"`
}

// ManagedRule is an enterprise approval rule prepended to the local policy.
// Managed rules can never be forgotten or overridden by user configuration.
type ManagedRule struct {
	Tool    string `json:"tool"`
	Pattern string `json:"pattern"`
	Effect  string `json:"effect,omitempty"`
	Label   string `json:"label,omitempty"`
}

// ManagedHook is an enterprise hook. Managed hooks run before global/project
// hooks, are not subject to the project SHA-256 trust flow, and fail closed.
type ManagedHook struct {
	Matcher   string `json:"matcher,omitempty"`
	Command   string `json:"command"`
	TimeoutMs int    `json:"timeoutMs,omitempty"`
}

// ManagedPolicy is the resolved system-level policy. Present is false when no
// managed policy files exist. FailClosed is set when the policy root or files
// exist but cannot be trusted (bad permissions, symlink, invalid JSON);
// callers must then degrade to the most restrictive approval mode and keep the
// sandbox enforced.
type ManagedPolicy struct {
	Present       bool
	FailClosed    bool
	Root          string
	Sources       []string
	Errors        []string
	ApprovalFloor ApprovalMode
	ForceSandbox  bool
	Tools         ManagedToolList
	Models        ManagedToolList
	MCP           ManagedToolList
	Plugins       ManagedToolList
	Rules         []ManagedRule
	Hooks         map[string][]ManagedHook
}

type managedPolicyDocument struct {
	Version       int                      `json:"version,omitempty"`
	ApprovalFloor ApprovalMode             `json:"approvalFloor,omitempty"`
	ForceSandbox  *bool                    `json:"forceSandbox,omitempty"`
	Tools         *ManagedToolList         `json:"tools,omitempty"`
	Models        *ManagedToolList         `json:"models,omitempty"`
	MCP           *ManagedToolList         `json:"mcp,omitempty"`
	Plugins       *ManagedToolList         `json:"plugins,omitempty"`
	Rules         []ManagedRule            `json:"rules,omitempty"`
	Hooks         map[string][]ManagedHook `json:"hooks,omitempty"`
}

func approvalStrictness(m ApprovalMode) int {
	switch m {
	case ApprovalAll:
		return 2
	case ApprovalWrites:
		return 1
	case ApprovalNever:
		return 0
	default:
		return -1
	}
}

// StricterApproval returns the stricter of two approval modes. An unknown
// mode is ignored; when both are unknown it returns "".
func StricterApproval(a, b ApprovalMode) ApprovalMode {
	if approvalStrictness(a) < approvalStrictness(b) {
		return b
	}
	if approvalStrictness(a) < 0 {
		return ""
	}
	return a
}

// managedFixedRoot returns the OS-level policy root. Windows resolves
// ProgramData through the Known Folder API (never the environment); a failed
// or untrustworthy resolution is an error so the caller can fail closed.
func managedFixedRoot() (string, error) {
	switch runtime.GOOS {
	case "windows":
		base, err := managedProgramDataResolver()
		if err != nil {
			return "", fmt.Errorf("无法通过 Windows Known Folder 解析 ProgramData：%w", err)
		}
		base = strings.TrimSpace(base)
		if base == "" || !filepath.IsAbs(base) || filepath.VolumeName(base) == "" {
			return "", fmt.Errorf("Windows Known Folder 返回无效的 ProgramData 路径 %q", base)
		}
		base = filepath.Clean(base)
		// A machine-wide known folder must not live inside a user profile or
		// the workspace, regardless of what the resolver returned.
		for _, unsafe := range []string{userHomeDir(), currentWorkDir()} {
			if unsafe != "" && withinPath(unsafe, base) {
				return "", fmt.Errorf("ProgramData Known Folder 位于用户目录/工作区内：%s", base)
			}
		}
		return filepath.Join(base, "Forge"), nil
	case "darwin":
		return filepath.Join("/Library", "Application Support", "Forge"), nil
	default:
		return filepath.Join("/etc", "forge"), nil
	}
}

func userHomeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Clean(home)
}

func currentWorkDir() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return filepath.Clean(cwd)
}

// withinPath reports whether child is equal to or below parent.
func withinPath(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

func failClosedManaged(root, reason string) *ManagedPolicy {
	return &ManagedPolicy{
		Present:       true,
		FailClosed:    true,
		Root:          root,
		Errors:        []string{reason},
		ApprovalFloor: ApprovalAll,
		ForceSandbox:  true,
	}
}

func managedRootSecure(root string, skipPlatform bool) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("managed policy root 不允许是符号链接：%s", root)
	}
	if !info.IsDir() {
		return fmt.Errorf("managed policy root 不是目录：%s", root)
	}
	if skipPlatform {
		return nil
	}
	return platformManagedRootSecure(root, info)
}

func managedFileSecure(path string, skipPlatform bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("managed policy 文件不允许是符号链接：%s", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("managed policy 文件不是普通文件：%s", path)
	}
	if skipPlatform {
		return nil
	}
	return platformManagedFileSecure(path, info)
}

// LoadManagedPolicy loads the fixed system policy root. A nil result means no
// managed policy is installed. Existence with any unreadable, malformed, or
// insecurely permissioned artifact returns a FailClosed policy instead of
// silently ignoring the failure.
func LoadManagedPolicy() *ManagedPolicy {
	root, err := managedFixedRoot()
	if err != nil {
		return failClosedManaged("", "无法确定安全的系统级 managed policy 路径："+err.Error())
	}
	override := managedPolicyRootOverride != ""
	if override {
		root = filepath.Clean(managedPolicyRootOverride)
		if !filepath.IsAbs(root) {
			return failClosedManaged(root, "managed policy 测试根不是绝对路径")
		}
	}
	if _, err := os.Lstat(root); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return failClosedManaged(root, "无法读取 managed policy 目录："+err.Error())
	}
	// Windows test roots live in user temp dirs whose ACL grants the current
	// user full control; the explicit platform check is exercised directly by
	// windows-specific tests. POSIX mode checks still run for test roots.
	skipPlatform := override && runtime.GOOS == "windows"
	if err := managedRootSecure(root, skipPlatform); err != nil {
		return failClosedManaged(root, err.Error())
	}

	out := &ManagedPolicy{Root: root, Hooks: map[string][]ManagedHook{}}
	allowLists := map[string]bool{}
	for _, name := range []string{managedPolicyFile, managedPolicyFile2} {
		path := filepath.Join(root, name)
		if _, err := os.Lstat(path); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return failClosedManaged(root, "无法读取 "+path+"："+err.Error())
		}
		if err := managedFileSecure(path, skipPlatform); err != nil {
			return failClosedManaged(root, err.Error())
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return failClosedManaged(root, "无法读取 "+path+"："+err.Error())
		}
		var pf managedPolicyDocument
		if err := json.Unmarshal(raw, &pf); err != nil {
			return failClosedManaged(root, name+" 不是合法 JSON："+err.Error())
		}
		if err := mergeManagedPolicy(out, pf, allowLists); err != nil {
			return failClosedManaged(root, name+"："+err.Error())
		}
		out.Present = true
		out.Sources = append(out.Sources, name)
	}
	if !out.Present {
		return nil
	}
	return out
}

func mergeManagedPolicy(dst *ManagedPolicy, src managedPolicyDocument, allowSeen map[string]bool) error {
	if src.ApprovalFloor != "" {
		if approvalStrictness(src.ApprovalFloor) < 0 {
			return fmt.Errorf("无效 approvalFloor %q", src.ApprovalFloor)
		}
		dst.ApprovalFloor = StricterApproval(dst.ApprovalFloor, src.ApprovalFloor)
	}
	if src.ForceSandbox != nil && *src.ForceSandbox {
		dst.ForceSandbox = true
	}
	for kind, list := range map[string]*ManagedToolList{
		"tools": src.Tools, "models": src.Models, "mcp": src.MCP, "plugins": src.Plugins,
	} {
		if list == nil {
			continue
		}
		for _, pat := range append(append([]string(nil), list.Allow...), list.Deny...) {
			if _, err := managedGlobToRegExp(pat); err != nil {
				return fmt.Errorf("%s 列表模式 %q 无效：%v", kind, pat, err)
			}
		}
	}
	mergeList := func(dstList *ManagedToolList, srcList *ManagedToolList, kind string) {
		if srcList == nil {
			return
		}
		if dstList.DenyAll {
			dstList.Allow = nil
		} else if allowSeen[kind] && len(dstList.Allow) > 0 && len(srcList.Allow) > 0 {
			inter := intersectStrings(dstList.Allow, srcList.Allow)
			if len(inter) == 0 {
				dstList.DenyAll = true
				dstList.Allow = nil
			} else {
				dstList.Allow = inter
			}
		} else if len(srcList.Allow) > 0 {
			dstList.Allow = append([]string(nil), srcList.Allow...)
		}
		dstList.Deny = append(dstList.Deny, srcList.Deny...)
		if len(srcList.Allow) > 0 {
			allowSeen[kind] = true
		}
	}
	mergeList(&dst.Tools, src.Tools, "tools")
	mergeList(&dst.Models, src.Models, "models")
	mergeList(&dst.MCP, src.MCP, "mcp")
	mergeList(&dst.Plugins, src.Plugins, "plugins")

	for _, r := range src.Rules {
		tool := strings.TrimSpace(r.Tool)
		pat := strings.TrimSpace(r.Pattern)
		if tool == "" || pat == "" {
			return fmt.Errorf("managed rule 缺少 tool/pattern")
		}
		effect := strings.ToLower(strings.TrimSpace(r.Effect))
		switch effect {
		case "", "allow", "ask", "deny":
		default:
			return fmt.Errorf("managed rule effect %q 无效", r.Effect)
		}
		if _, err := managedGlobToRegExp(pat); err != nil {
			return fmt.Errorf("managed rule pattern %q 无效：%v", pat, err)
		}
		r.Tool, r.Pattern, r.Effect = tool, pat, effect
		if r.Label == "" {
			r.Label = tool + ":" + pat
		}
		dst.Rules = append(dst.Rules, r)
	}
	for event, hooks := range src.Hooks {
		canonical, ok := normalizeManagedHookEvent(event)
		if !ok {
			return fmt.Errorf("未知 managed hook 事件 %q", event)
		}
		for _, h := range hooks {
			if strings.TrimSpace(h.Command) == "" {
				return fmt.Errorf("managed hook %s 缺少 command", canonical)
			}
			if h.Matcher != "" {
				if _, err := regexp.Compile(h.Matcher); err != nil {
					return fmt.Errorf("managed hook matcher %q 无效：%v", h.Matcher, err)
				}
			}
			if h.TimeoutMs < 0 || h.TimeoutMs > 60_000 {
				return fmt.Errorf("managed hook timeoutMs %d 超出范围", h.TimeoutMs)
			}
			dst.Hooks[canonical] = append(dst.Hooks[canonical], h)
		}
	}
	return nil
}

func normalizeManagedHookEvent(event string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(event)) {
	case "pretooluse":
		return "PreToolUse", true
	case "posttooluse":
		return "PostToolUse", true
	case "sessionstart":
		return "SessionStart", true
	case "userpromptsubmit":
		return "UserPromptSubmit", true
	case "stop":
		return "Stop", true
	case "notification":
		return "Notification", true
	default:
		return "", false
	}
}

func intersectStrings(a, b []string) []string {
	if len(b) == 0 {
		return append([]string(nil), a...)
	}
	if len(a) == 0 {
		return append([]string(nil), b...)
	}
	inB := make(map[string]bool, len(b))
	for _, s := range b {
		inB[s] = true
	}
	var out []string
	for _, s := range a {
		if inB[s] {
			out = append(out, s)
		}
	}
	return out
}

// managedGlobToRegExp mirrors security.GlobMatch without importing security
// (security imports config). "**" spans separators, "*" and "?" do not.
func managedGlobToRegExp(pattern string) (*regexp.Regexp, error) {
	var out strings.Builder
	out.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch c {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				out.WriteString(".*")
				i++
			} else {
				out.WriteString(`[^/]*`)
			}
		case '?':
			out.WriteString(`[^/]`)
		default:
			if strings.ContainsRune(`.+^${}()|[]\`, rune(c)) {
				out.WriteByte('\\')
			}
			out.WriteByte(c)
		}
	}
	out.WriteString("$")
	return regexp.Compile(out.String())
}

// managedListAllowed applies deny-wins / allowlist semantics to candidates.
func managedListAllowed(list ManagedToolList, candidates ...string) bool {
	if len(candidates) == 0 {
		return true
	}
	matchAny := func(patterns []string) bool {
		for _, pat := range patterns {
			re, err := managedGlobToRegExp(pat)
			if err != nil {
				continue
			}
			for _, c := range candidates {
				if re.MatchString(c) {
					return true
				}
			}
		}
		return false
	}
	if matchAny(list.Deny) {
		return false
	}
	if list.DenyAll {
		return false
	}
	if len(list.Allow) == 0 {
		return true
	}
	return matchAny(list.Allow)
}

// ToolAllowed reports whether a tool name satisfies the managed tool lists.
func (m *ManagedPolicy) ToolAllowed(name string) bool {
	if m == nil || (!m.Present && !m.FailClosed) {
		return true
	}
	return managedListAllowed(m.Tools, name)
}

// MCPAllowed reports whether an MCP tool/server satisfies the managed MCP
// lists. Both the full mcp__<server>__<tool> name and the bare server name are
// matched, so patterns may target either.
func (m *ManagedPolicy) MCPAllowed(name string) bool {
	if m == nil || (!m.Present && !m.FailClosed) {
		return true
	}
	candidates := []string{name}
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		server := rest
		if idx := strings.Index(server, "__"); idx >= 0 {
			server = server[:idx]
		}
		candidates = append(candidates, server, "mcp__"+server)
	}
	return managedListAllowed(m.MCP, candidates...)
}

// PluginAllowed reports whether a plugin/knowledge tool may be registered.
func (m *ManagedPolicy) PluginAllowed(name string) bool {
	if m == nil || (!m.Present && !m.FailClosed) {
		return true
	}
	return managedListAllowed(m.Plugins, name)
}

// ModelAllowed reports whether the selected model satisfies the managed model
// lists.
func (m *ManagedPolicy) ModelAllowed(model string) bool {
	if m == nil || (!m.Present && !m.FailClosed) || strings.TrimSpace(model) == "" {
		return true
	}
	return managedListAllowed(m.Models, model)
}

// HasHooks reports whether any managed hook is configured.
func (m *ManagedPolicy) HasHooks() bool {
	if m == nil {
		return false
	}
	for _, list := range m.Hooks {
		if len(list) > 0 {
			return true
		}
	}
	return false
}
